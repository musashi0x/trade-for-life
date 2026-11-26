package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// LinkStore is the slice of the Telegram link store the bot needs. The
// full store is the *store.TelegramStore from internal/store; this
// interface is what the bot depends on so the test can swap a fake.
type LinkStore interface {
	// ConsumeLinkToken atomically claims the token for the user and
	// records the chat_id. Returns true on success, false on a stale
	// or wrong token.
	ConsumeLinkToken(ctx context.Context, userID, token string, chatID int64) (bool, error)
}

// TokenStore is the Redis-shaped layer for the one-time link tokens. The
// 10-minute TTL is enforced here, not in Postgres, so a successful link
// does not leave a dead token row in the database.
type TokenStore struct {
	rdb *redis.Client
	ttl time.Duration
}

// NewTokenStore builds the token store with the default 10-minute TTL.
func NewTokenStore(rdb *redis.Client) *TokenStore {
	return &TokenStore{rdb: rdb, ttl: 10 * time.Minute}
}

// linkKey is the user -> token direction, used to find and invalidate a
// user's outstanding token.
func linkKey(userID string) string { return "tfl:tg:link:" + userID }

// linkRevKey is the token -> user direction, used by the bot's /start
// handler to resolve the user in one GET rather than a scan.
func linkRevKey(token string) string { return "tfl:tg:linkrev:" + token }

// Mint generates a random 16-byte hex token and stores it under
// tfl:tg:link:<user_id> with the configured TTL. The token is returned
// to the caller; the user_id is the value the bot will use to look it
// up on /start.
//
// A reverse-lookup key tfl:tg:linkrev:<token> -> <user_id> is also
// written with the same TTL, so the bot's /start handler can resolve
// the user from a token in one GET rather than scanning keys.
func (t *TokenStore) Mint(ctx context.Context, userID string) (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)

	// Invalidate the user's previous token, if one is still within its
	// TTL. Overwriting tfl:tg:link:<user> alone would leave the old
	// reverse key alive, so an abandoned link would still resolve a user
	// and then fail the link_token check in Postgres — a correct refusal
	// reported to the user with the wrong cause.
	prev, err := t.Lookup(ctx, userID)
	if err != nil {
		return "", err
	}

	pipe := t.rdb.Pipeline()
	if prev != "" && prev != token {
		pipe.Del(ctx, linkRevKey(prev))
	}
	pipe.Set(ctx, linkKey(userID), token, t.ttl)
	pipe.Set(ctx, linkRevKey(token), userID, t.ttl)
	if _, err := pipe.Exec(ctx); err != nil {
		return "", err
	}
	return token, nil
}

// Lookup returns the token currently associated with the user, or "" if
// no token is active. The bot calls this when /start arrives; a missing
// token means the user clicked an old link and needs to regenerate.
func (t *TokenStore) Lookup(ctx context.Context, userID string) (string, error) {
	v, err := t.rdb.Get(ctx, linkKey(userID)).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return v, err
}

// Consume deletes the token. Called after a successful link. The
// reverse-lookup key is also deleted so a token cannot be replayed
// after a successful link.
func (t *TokenStore) Consume(ctx context.Context, userID, token string) error {
	pipe := t.rdb.Pipeline()
	pipe.Del(ctx, linkKey(userID))
	pipe.Del(ctx, linkRevKey(token))
	_, err := pipe.Exec(ctx)
	return err
}

// Revoke drops the user's outstanding token, if any. The API calls this
// when the user revokes their link, so a token minted moments before the
// revoke cannot be used to complete a link afterwards. Revoking with no
// token outstanding is a no-op.
func (t *TokenStore) Revoke(ctx context.Context, userID string) error {
	prev, err := t.Lookup(ctx, userID)
	if err != nil {
		return err
	}
	pipe := t.rdb.Pipeline()
	pipe.Del(ctx, linkKey(userID))
	if prev != "" {
		pipe.Del(ctx, linkRevKey(prev))
	}
	_, err = pipe.Exec(ctx)
	return err
}

// Bot owns the long-poll loop and the /start handler. The dispatcher
// process holds a single Bot and runs HandleUpdate on every Update
// returned by GetUpdates.
type Bot struct {
	client   *Client
	tokens   *TokenStore
	store    LinkStore
	commands CommandSource
	pending  *PendingStore
	logger   *slog.Logger
	botName  string
}

// BotOptions configures a Bot. BotName is the @handle without the leading
// @, used to populate the deep link response.
type BotOptions struct {
	Client *Client
	Tokens *TokenStore
	Store  LinkStore
	// Commands answers /pnl, /positions and /bot; nil leaves only /start and /help.
	Commands CommandSource
	// Pending holds trade previews awaiting Confirm; nil turns the trading commands off.
	Pending *PendingStore
	Logger  *slog.Logger
	BotName string
}

// NewBot builds a Bot.
func NewBot(opts BotOptions) *Bot {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Bot{
		client:   opts.Client,
		tokens:   opts.Tokens,
		store:    opts.Store,
		commands: opts.Commands,
		pending:  opts.Pending,
		logger:   logger,
		botName:  opts.BotName,
	}
}

// BotName returns the bot's @handle, used to build the deep link in
// the API's link response.
func (b *Bot) BotName() string { return b.botName }

// HandleUpdate is the entry point the long-poll loop calls for each
// update. It handles /start <token> and the chat commands; every other
// update is acknowledged and ignored, so the offset advances cleanly.
func (b *Bot) HandleUpdate(ctx context.Context, u Update) {
	if u.CallbackQuery != nil {
		b.handleCallback(ctx, u.CallbackQuery)
		return
	}
	if u.Message == nil || u.Message.Text == "" {
		return
	}
	text := strings.TrimSpace(u.Message.Text)
	chatID := u.Message.Chat.ID
	chatType := u.Message.Chat.Type
	if name, _ := commandName(text); name != "start" {
		b.handleCommand(ctx, chatID, chatType == "private", text)
		return
	}

	if chatType != "private" {
		// A group or supergroup is not a valid link target. Tell the
		// user to message the bot directly; do not write to the link
		// store.
		if err := b.client.SendMessage(ctx, chatID,
			"Vui lòng nhắn tin trực tiếp với tôi để liên kết tài khoản của bạn."); err != nil {
			b.logger.Warn("telegram.bot.send_failed", "reason", "non_private_chat", "error", err.Error())
		}
		return
	}

	parts := strings.Fields(text)
	if len(parts) < 2 {
		if err := b.client.SendMessage(ctx, chatID,
			"Để liên kết, vui lòng mở trang Cài đặt Telegram trên Trade-for-Life và bấm Liên kết ngay."); err != nil {
			b.logger.Warn("telegram.bot.send_failed", "reason", "no_token", "error", err.Error())
		}
		return
	}
	token := parts[1]

	// Resolve the user_id from the token. Tokens are stored as
	// tfl:tg:link:<user_id> -> <token>; we need the reverse lookup.
	// The TokenStore API gives us the token-by-user form, so we
	// reverse-iterate: scan keys is too expensive, so the user side
	// of the link flow stores a separate reverse map. The Redis key
	// layout is tfl:tg:linkrev:<token> -> <user_id>.
	userID, err := b.lookupUserByToken(ctx, token)
	if err != nil {
		b.logger.Warn("telegram.bot.lookup_failed", "error", err.Error())
		return
	}
	if userID == "" {
		if err := b.client.SendMessage(ctx, chatID,
			"Liên kết đã hết hạn. Vui lòng mở lại trang Cài đặt Telegram và bấm Liên kết ngay."); err != nil {
			b.logger.Warn("telegram.bot.send_failed", "reason", "expired_token", "error", err.Error())
		}
		return
	}

	ok, err := b.store.ConsumeLinkToken(ctx, userID, token, chatID)
	if err != nil {
		b.logger.Warn("telegram.bot.consume_failed", "user_id", userID, "error", err.Error())
		return
	}
	if !ok {
		if err := b.client.SendMessage(ctx, chatID,
			"Liên kết đã hết hạn hoặc đã được sử dụng. Vui lòng thử lại từ trang Cài đặt."); err != nil {
			b.logger.Warn("telegram.bot.send_failed", "reason", "consume_false", "error", err.Error())
		}
		return
	}

	if err := b.tokens.Consume(ctx, userID, token); err != nil {
		b.logger.Warn("telegram.bot.token_consume_failed", "user_id", userID, "error", err.Error())
	}
	if err := b.client.SendMessage(ctx, chatID,
		"Liên kết thành công! Bạn sẽ nhận được cảnh báo EMA trên Telegram khi có tín hiệu."); err != nil {
		b.logger.Warn("telegram.bot.welcome_failed", "user_id", userID, "error", err.Error())
	}

	b.logger.Info("telegram.bot.linked", "user_id", userID)
}

// lookupUserByToken is the reverse-lookup. The TokenStore keeps a
// secondary key tfl:tg:linkrev:<token> -> <user_id> with the same TTL
// as the primary, so this is one Redis GET rather than a scan.
func (b *Bot) lookupUserByToken(ctx context.Context, token string) (string, error) {
	if b.tokens == nil || b.tokens.rdb == nil {
		return "", fmt.Errorf("token store not configured")
	}
	v, err := b.tokens.rdb.Get(ctx, linkRevKey(token)).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return v, err
}
