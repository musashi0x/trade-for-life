package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeCommands answers for chat 555 only, as user_1, and records toggles and trades.
type fakeCommands struct {
	enabled  bool
	toggles  []bool
	pnlErr   error
	asked    []string
	unlinked bool // chat 555 loses its link

	previews   []TradeAction
	previewErr error
	executed   []TradeAction
	orderIDs   []string
	execErr    error
}

func (f *fakeCommands) UserForChat(_ context.Context, chatID int64) (string, error) {
	if chatID == 555 && !f.unlinked {
		return "user_1", nil
	}
	return "", nil
}

func (f *fakeCommands) PreviewTrade(_ context.Context, userID string, a *TradeAction) (TradePreview, error) {
	a.PositionID = "pos-1"
	f.previews = append(f.previews, *a)
	return TradePreview{Side: "LONG", Leverage: 10, Quantity: "0.001", PositionQty: "0.002", Mark: "64000",
		UnrealizedPnl: "1.5", Last: "64000", Notional: "448", Available: "1000"}, f.previewErr
}

func (f *fakeCommands) ExecuteTrade(_ context.Context, userID string, a TradeAction, clientOrderID string) (TradeResult, error) {
	f.executed = append(f.executed, a)
	f.orderIDs = append(f.orderIDs, clientOrderID)
	return TradeResult{Side: "SELL", Quantity: "0.001", Price: "64010", NetPnl: "0.5", Remaining: "0.001",
		Trigger: a.Price, Canceled: a.Off, Leverage: 10}, f.execErr
}

func (f *fakeCommands) Positions(_ context.Context, userID string) ([]PositionLine, error) {
	f.asked = append(f.asked, userID)
	return []PositionLine{
		{Symbol: "HBARUSDT", Side: "LONG", Leverage: 3, Quantity: "4516.000000000000000000", Entry: "0.06646",
			Mark: "0.06655", UnrealizedPnl: "0.40644", ROE: "0.004062", Bot: true},
		{Symbol: "BTCUSDT", Side: "SHORT", Leverage: 10, Quantity: "0.002", Entry: "75000"},
	}, nil
}

func (f *fakeCommands) PnL(_ context.Context, userID string) (PnLReport, error) {
	f.asked = append(f.asked, userID)
	return PnLReport{
		Total: "0.12", Today: PnLPeriod{PnL: "12.4", Fraction: "0.0012"}, Week: PnLPeriod{PnL: "-20.333"},
		Month: PnLPeriod{PnL: "0", Fraction: "0"}, Bot: &BotPnL{Realized: "31.2", Unrealized: "4.12", Open: 1, Trades: 9, Wins: 5},
	}, f.pnlErr
}

func (f *fakeCommands) Bot(_ context.Context, _ string) (BotReport, error) {
	return BotReport{Enabled: f.enabled, Timeframe: "4h", MarginUSDT: "100", Leverage: 3, MaxPositions: 5,
		StopLossPct: "2", TakeProfitPct: "4", Open: 1}, nil
}

func (f *fakeCommands) SetBotEnabled(ctx context.Context, userID string, enabled bool) (BotReport, error) {
	f.toggles = append(f.toggles, enabled)
	f.enabled = enabled
	return f.Bot(ctx, userID)
}

func newCommandBot(t *testing.T) (*Bot, *fakeCommands, *sentMessages) {
	t.Helper()
	bot, _, _, sent := newTestBot(t)
	cmds := &fakeCommands{}
	bot.commands = cmds
	return bot, cmds, sent
}

func TestCommandsAnswerTheLinkedUser(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent := newCommandBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/positions"))
	want := "📊 VỊ THẾ ĐANG MỞ (2)\n\n🤖 HBARUSDT LONG 3x\nKL 4,516 · Vào 0.06646 · Mark 0.06655\nPnL +0.41 USDT (+0.41%)" +
		"\n\nBTCUSDT SHORT 10x\nKL 0.002 · Vào 75,000 · Mark n/a\nPnL n/a (giá mark cũ)"
	if got := sent.last(); got != want {
		t.Errorf("/positions:\n%s\nwant\n%s", got, want)
	}

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/pnl@TradeForLifeBot"))
	for _, part := range []string{"Hôm nay: +12.40 USDT (+0.12%)", "7 ngày: -20.33 USDT\n", "30 ngày: +0.00 USDT (+0.00%)",
		"Tổng: +0.12 USDT", "Đã chốt: +31.20 USDT (9 lệnh, thắng 55%)", "Đang mở: +4.12 USDT (1 vị thế)"} {
		if !strings.Contains(sent.last(), part) {
			t.Errorf("/pnl reply lacks %q:\n%s", part, sent.last())
		}
	}
	if len(cmds.asked) != 2 || cmds.asked[0] != "user_1" || cmds.asked[1] != "user_1" {
		t.Errorf("asked for %v, want user_1 twice", cmds.asked)
	}
}

func TestBotCommandToggles(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent := newCommandBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/bot"))
	if !strings.HasPrefix(sent.last(), "🤖 BOT: ĐANG TẮT") || !strings.HasSuffix(sent.last(), "/bot on để bật.") {
		t.Errorf("/bot: %q", sent.last())
	}
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/bot ON"))
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/bot off"))
	if len(cmds.toggles) != 2 || !cmds.toggles[0] || cmds.toggles[1] {
		t.Errorf("toggles = %v, want [true false]", cmds.toggles)
	}
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/bot maybe"))
	if len(cmds.toggles) != 2 || !strings.HasPrefix(sent.last(), "Dùng /bot") {
		t.Errorf("/bot maybe toggled or replied %q", sent.last())
	}
}

func TestCommandsRefuseUnlinkedAndGroupChats(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent := newCommandBot(t)

	bot.HandleUpdate(ctx, startUpdate(777, "private", "/pnl"))
	if sent.last() != msgNotLinked {
		t.Errorf("unlinked chat got %q", sent.last())
	}
	bot.HandleUpdate(ctx, startUpdate(555, "group", "/bot off"))
	if sent.last() != msgPrivate || len(cmds.toggles) != 0 || len(cmds.asked) != 0 {
		t.Errorf("group chat got %q, toggles %v, asked %v", sent.last(), cmds.toggles, cmds.asked)
	}
}

func TestCommandErrorsAndOtherText(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent := newCommandBot(t)

	cmds.pnlErr = ErrFeatureOff
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/pnl"))
	if sent.last() != msgFuturesOff {
		t.Errorf("feature off got %q", sent.last())
	}
	cmds.pnlErr = errors.New("db down")
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/pnl"))
	if sent.last() != msgFailed {
		t.Errorf("failure got %q", sent.last())
	}

	n := len(sent.text)
	bot.HandleUpdate(ctx, startUpdate(555, "private", "hello"))
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/unknown"))
	if len(sent.text) != n {
		t.Errorf("plain text or an unknown command got a reply: %v", sent.text[n:])
	}

	bot.HandleUpdate(ctx, startUpdate(777, "private", "/help"))
	if !strings.Contains(sent.last(), "/bot — ") || !strings.Contains(sent.last(), "/pnl — ") {
		t.Errorf("/help: %q", sent.last())
	}
}

func TestCommandsOffWithoutASource(t *testing.T) {
	ctx := context.Background()
	bot, _, _, sent := newTestBot(t)
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/pnl"))
	if len(sent.text) != 0 {
		t.Errorf("a bot without commands replied %v", sent.text)
	}
}
