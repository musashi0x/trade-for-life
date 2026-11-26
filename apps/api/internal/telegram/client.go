// Package telegram owns the bot client and the long-poll update handler.
//
// The client is a thin HTTP wrapper around the Telegram Bot API. It is
// used by:
//
//   - the dispatcher, which sends outbound alert messages and respects
//     the 429 Retry-After response, and
//   - the bot's /start handler, which calls GetUpdates via long-poll to
//     receive the user's link initiation.
//
// The package does not know about users, watchlists, or alerts; it only
// models the Telegram-side surface.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// BotAPI is the base URL of the Telegram Bot API. Overridable in tests.
const BotAPI = "https://api.telegram.org"

// ErrRateLimited is returned by SendMessage when Telegram responds 429.
// RetryAfter carries the server's requested delay; zero means "no
// Retry-After header was set, treat as default".
type ErrRateLimited struct {
	RetryAfter time.Duration
}

func (e *ErrRateLimited) Error() string {
	return fmt.Sprintf("telegram rate limited, retry after %s", e.RetryAfter)
}

// ErrChatUnreachable is wrapped into the error returned when Telegram
// answers 403: the user blocked the bot, deleted their account, or never
// opened a chat with it. Retrying cannot succeed until the user acts, so
// the dispatcher revokes the link when it sees this error.
var ErrChatUnreachable = errors.New("telegram chat unreachable")

// IsRateLimited reports whether err is or wraps an ErrRateLimited.
func IsRateLimited(err error) bool {
	var rl *ErrRateLimited
	return errors.As(err, &rl)
}

// Client is a Bot API client. Construct with New and a token; the client
// is safe for concurrent use.
type Client struct {
	token  string
	api    string // base URL, default BotAPI
	http   *http.Client
	logger *slog.Logger
}

// ClientOptions configures a Client. Logger is optional.
type ClientOptions struct {
	Token  string
	API    string
	HTTP   *http.Client
	Logger *slog.Logger
}

// NewClient builds a Client. An empty token is allowed: the dispatcher
// uses this fact to log `telegram.disabled` and exit cleanly without
// the client ever being used.
func NewClient(opts ClientOptions) *Client {
	api := opts.API
	if api == "" {
		api = BotAPI
	}
	httpClient := opts.HTTP
	if httpClient == nil {
		// GetUpdates long-polls with a server-side hold of up to 25s
		// (see cmd/telegram-dispatcher's runLongPoll); the client
		// timeout must exceed that or every idle poll aborts with
		// "context deadline exceeded" before Telegram can respond.
		httpClient = &http.Client{Timeout: 35 * time.Second}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{token: opts.Token, api: api, http: httpClient, logger: logger}
}

// Enabled reports whether the client has a token and can call the API.
func (c *Client) Enabled() bool { return c.token != "" }

// Update is the small subset of a Telegram Update the bot cares about.
// The full Telegram schema is much larger; this struct only covers the
// fields the /start handler reads.
type Update struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		Text string `json:"text"`
		From *struct {
			ID        int64  `json:"id"`
			Username  string `json:"username"`
			FirstName string `json:"first_name"`
		} `json:"from"`
	} `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// CallbackQuery is a press of an inline keyboard button. Message is nil when the message
// is too old for Telegram to include.
type CallbackQuery struct {
	ID      string           `json:"id"`
	Message *CallbackMessage `json:"message,omitempty"`
	Data    string           `json:"data"`
}

// CallbackMessage is the message whose button was pressed.
type CallbackMessage struct {
	MessageID int64 `json:"message_id"`
	Chat      struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
}

// Button is one inline keyboard button; Data comes back in the CallbackQuery (≤ 64 bytes).
type Button struct{ Text, Data string }

// GetUpdates calls getUpdates with the given long-poll timeout. The
// offset lets the caller ack previously processed updates; pass 0 to
// receive all pending updates.
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	q := url.Values{}
	q.Set("timeout", strconv.Itoa(timeoutSec))
	if offset > 0 {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	q.Set("allowed_updates", `["message","callback_query"]`)

	var resp struct {
		OK     bool     `json:"ok"`
		Result []Update `json:"result"`
	}
	if err := c.call(ctx, "getUpdates", q, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Result, nil
}

// SendMessage posts a plain-text message to a chat. Markdown and HTML
// are intentionally not supported: the message format is simple enough
// that plain text is the most reliable cross-client rendering, and it
// avoids the escaping pitfalls of MarkdownV2 (every "." "!" "-" "(" in
// a price would need to be escaped).
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string) error {
	form := url.Values{}
	form.Set("chat_id", strconv.FormatInt(chatID, 10))
	form.Set("text", text)
	return c.call(ctx, "sendMessage", nil, form, nil)
}

// SendMessageWithButtons posts a plain-text message with an inline keyboard, one slice per row.
func (c *Client) SendMessageWithButtons(ctx context.Context, chatID int64, text string, rows [][]Button) error {
	markup, err := inlineKeyboard(rows)
	if err != nil {
		return err
	}
	form := url.Values{}
	form.Set("chat_id", strconv.FormatInt(chatID, 10))
	form.Set("text", text)
	form.Set("reply_markup", markup)
	return c.call(ctx, "sendMessage", nil, form, nil)
}

// AnswerCallbackQuery acknowledges a button press, which stops the client's spinner; a
// non-empty text shows as a short notice.
func (c *Client) AnswerCallbackQuery(ctx context.Context, id, text string) error {
	form := url.Values{}
	form.Set("callback_query_id", id)
	if text != "" {
		form.Set("text", text)
	}
	return c.call(ctx, "answerCallbackQuery", nil, form, nil)
}

// EditMessageText replaces a message's text; without a reply_markup Telegram also drops its
// inline keyboard, so a confirmed preview cannot be pressed again.
func (c *Client) EditMessageText(ctx context.Context, chatID, messageID int64, text string) error {
	form := url.Values{}
	form.Set("chat_id", strconv.FormatInt(chatID, 10))
	form.Set("message_id", strconv.FormatInt(messageID, 10))
	form.Set("text", text)
	return c.call(ctx, "editMessageText", nil, form, nil)
}

func inlineKeyboard(rows [][]Button) (string, error) {
	type button struct {
		Text string `json:"text"`
		Data string `json:"callback_data"`
	}
	keyboard := make([][]button, len(rows))
	for i, row := range rows {
		keyboard[i] = make([]button, len(row))
		for j, b := range row {
			keyboard[i][j] = button{Text: b.Text, Data: b.Data}
		}
	}
	raw, err := json.Marshal(map[string]any{"inline_keyboard": keyboard})
	if err != nil {
		return "", fmt.Errorf("encode inline keyboard: %w", err)
	}
	return string(raw), nil
}

// SetMyCommands replaces the bot's "/" menu.
func (c *Client) SetMyCommands(ctx context.Context, commands []Command) error {
	type entry struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	list := make([]entry, len(commands))
	for i, cmd := range commands {
		list[i] = entry{Command: cmd.Name, Description: cmd.Description}
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return fmt.Errorf("encode commands: %w", err)
	}
	form := url.Values{}
	form.Set("commands", string(raw))
	return c.call(ctx, "setMyCommands", nil, form, nil)
}

// apiError is the shape Telegram returns on a non-2xx response.
type apiError struct {
	OK          bool   `json:"ok"`
	ErrorCode   int    `json:"error_code"`
	Description string `json:"description"`
	Parameters  *struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters,omitempty"`
}

// call is the single chokepoint for HTTP. It marshals the body, honours
// 429, and decodes the response into out.
func (c *Client) call(ctx context.Context, method string, query url.Values, form url.Values, out any) error {
	u := c.api + "/bot" + c.token + "/" + method
	if query != nil {
		u += "?" + query.Encode()
	}

	var body io.Reader
	if form != nil {
		body = bytes.NewReader([]byte(form.Encode()))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, body)
	if err != nil {
		return err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		var ae apiError
		if jsonErr := json.Unmarshal(raw, &ae); jsonErr == nil && ae.Parameters != nil {
			return &ErrRateLimited{RetryAfter: time.Duration(ae.Parameters.RetryAfter) * time.Second}
		}
		return &ErrRateLimited{RetryAfter: time.Second}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var ae apiError
		_ = json.Unmarshal(raw, &ae)
		if resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("telegram %s: %d %s: %w", method, resp.StatusCode, ae.Description, ErrChatUnreachable)
		}
		return fmt.Errorf("telegram %s: %d %s", method, resp.StatusCode, ae.Description)
	}

	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}
