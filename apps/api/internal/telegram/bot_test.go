package telegram

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// fakeLinkStore is the LinkStore the bot writes through. It records
// every consume attempt so a test can assert that a rejected token
// never reached Postgres.
type fakeLinkStore struct {
	mu       sync.Mutex
	token    string // the token the row currently holds; "" means none
	userID   string
	chatID   int64
	consumed bool
	attempts int
}

func (f *fakeLinkStore) ConsumeLinkToken(_ context.Context, userID, token string, chatID int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts++
	if f.token == "" || f.token != token || f.userID != userID {
		return false, nil
	}
	f.token = ""
	f.chatID = chatID
	f.consumed = true
	return true, nil
}

// sentMessages captures the text of every sendMessage call the bot makes,
// so a test can assert which Vietnamese reply the user actually got.
type sentMessages struct {
	mu      sync.Mutex
	text    []string
	markups []string // reply_markup of each sendMessage, "" for plain text
	edits   []string // text of each editMessageText
	answers int      // answerCallbackQuery calls
}

func (s *sentMessages) add(t string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text = append(s.text, t)
}

func (s *sentMessages) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.text) == 0 {
		return ""
	}
	return s.text[len(s.text)-1]
}

// newTestBot wires a Bot against miniredis and an httptest stand-in for
// the Bot API, so the /start path runs through the real Client and the
// real TokenStore. Only Postgres is faked.
func newTestBot(t *testing.T) (*Bot, *TokenStore, *fakeLinkStore, *sentMessages) {
	t.Helper()

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	sent := &sentMessages{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			sent.add(r.PostForm.Get("text"))
			sent.mu.Lock()
			sent.markups = append(sent.markups, r.PostForm.Get("reply_markup"))
			sent.mu.Unlock()
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			sent.mu.Lock()
			sent.edits = append(sent.edits, r.PostForm.Get("text"))
			sent.mu.Unlock()
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			sent.mu.Lock()
			sent.answers++
			sent.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(srv.Close)

	tokens := NewTokenStore(rdb)
	store := &fakeLinkStore{userID: "user_1"}
	bot := NewBot(BotOptions{
		Client:  NewClient(ClientOptions{Token: "test-token", API: srv.URL, HTTP: srv.Client()}),
		Tokens:  tokens,
		Store:   store,
		Pending: NewPendingStore(rdb),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		BotName: "TradeForLifeBot",
	})
	return bot, tokens, store, sent
}

// startUpdate builds the /start update the long-poll loop would hand to
// HandleUpdate.
func startUpdate(chatID int64, chatType, text string) Update {
	var u Update
	u.Message = new(struct {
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
	})
	u.Message.Chat.ID = chatID
	u.Message.Chat.Type = chatType
	u.Message.Text = text
	return u
}

func TestBot_HandleUpdate_LinksOnFreshToken(t *testing.T) {
	ctx := context.Background()
	bot, tokens, store, sent := newTestBot(t)

	token, err := tokens.Mint(ctx, "user_1")
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	store.token = token

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/start "+token))

	if !store.consumed {
		t.Fatal("expected the link to be consumed")
	}
	if store.chatID != 555 {
		t.Errorf("chat_id: got %d want 555", store.chatID)
	}
	if !strings.Contains(sent.last(), "Liên kết thành công") {
		t.Errorf("reply: got %q", sent.last())
	}
	// Both Redis keys are gone, so the token cannot be replayed.
	if v, _ := tokens.Lookup(ctx, "user_1"); v != "" {
		t.Errorf("expected the token to be consumed from Redis, got %q", v)
	}
}

// A second mint supersedes the first. The superseded token must not
// link, and the user must be told to regenerate the link rather than
// that the token was already used — the first token was never used.
func TestBot_HandleUpdate_SupersededTokenIsRejected(t *testing.T) {
	ctx := context.Background()
	bot, tokens, store, sent := newTestBot(t)

	first, err := tokens.Mint(ctx, "user_1")
	if err != nil {
		t.Fatalf("mint first: %v", err)
	}
	second, err := tokens.Mint(ctx, "user_1")
	if err != nil {
		t.Fatalf("mint second: %v", err)
	}
	if first == second {
		t.Fatal("expected the second mint to produce a different token")
	}
	store.token = second

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/start "+first))

	if store.consumed {
		t.Error("expected the superseded token not to link")
	}
	if store.attempts != 0 {
		t.Errorf("expected the superseded token to be rejected before Postgres, got %d attempts", store.attempts)
	}
	if !strings.Contains(sent.last(), "Liên kết đã hết hạn. Vui lòng mở lại trang") {
		t.Errorf("expected the regenerate-link reply, got %q", sent.last())
	}

	// The surviving token still works.
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/start "+second))
	if !store.consumed {
		t.Error("expected the current token to link")
	}
}

// Revoking drops the outstanding token, so a /start that arrives after
// the revoke cannot undo it.
func TestBot_HandleUpdate_RevokedTokenCannotLink(t *testing.T) {
	ctx := context.Background()
	bot, tokens, store, sent := newTestBot(t)

	token, err := tokens.Mint(ctx, "user_1")
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	store.token = token

	if err := tokens.Revoke(ctx, "user_1"); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/start "+token))

	if store.consumed {
		t.Error("expected a revoked token not to link")
	}
	if !strings.Contains(sent.last(), "Liên kết đã hết hạn") {
		t.Errorf("reply: got %q", sent.last())
	}
}

// The reply-only paths: none of them may touch Postgres.
func TestBot_HandleUpdate_RejectedPaths(t *testing.T) {
	cases := []struct {
		name     string
		chatType string
		text     string
		wantText string
	}{
		{
			name:     "group chat is not a link target",
			chatType: "group",
			text:     "/start sometoken",
			wantText: "Vui lòng nhắn tin trực tiếp",
		},
		{
			name:     "supergroup chat is not a link target",
			chatType: "supergroup",
			text:     "/start sometoken",
			wantText: "Vui lòng nhắn tin trực tiếp",
		},
		{
			name:     "bare /start carries no token",
			chatType: "private",
			text:     "/start",
			wantText: "mở trang Cài đặt Telegram",
		},
		{
			name:     "unknown token",
			chatType: "private",
			text:     "/start deadbeef",
			wantText: "Liên kết đã hết hạn",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			bot, _, store, sent := newTestBot(t)

			bot.HandleUpdate(ctx, startUpdate(555, tc.chatType, tc.text))

			if store.attempts != 0 {
				t.Errorf("expected no Postgres write, got %d attempts", store.attempts)
			}
			if !strings.Contains(sent.last(), tc.wantText) {
				t.Errorf("reply: got %q want it to contain %q", sent.last(), tc.wantText)
			}
		})
	}
}

// A non-/start message is ignored outright: no reply, no write.
func TestBot_HandleUpdate_IgnoresNonStartMessages(t *testing.T) {
	ctx := context.Background()
	bot, _, store, sent := newTestBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "hello"))

	if store.attempts != 0 {
		t.Errorf("expected no Postgres write, got %d attempts", store.attempts)
	}
	if sent.last() != "" {
		t.Errorf("expected no reply, got %q", sent.last())
	}
}
