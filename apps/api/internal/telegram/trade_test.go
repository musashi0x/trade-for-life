package telegram

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// newTradeBot is newCommandBot with a pending store on a miniredis the test controls.
func newTradeBot(t *testing.T) (*Bot, *fakeCommands, *sentMessages, *miniredis.Miniredis) {
	t.Helper()
	bot, cmds, sent := newCommandBot(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	bot.pending = NewPendingStore(rdb)
	return bot, cmds, sent, mr
}

// lastButtons decodes the inline keyboard of the last message sent.
func lastButtons(t *testing.T, sent *sentMessages) [][]struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
} {
	t.Helper()
	sent.mu.Lock()
	defer sent.mu.Unlock()
	var markup struct {
		Keyboard [][]struct {
			Text string `json:"text"`
			Data string `json:"callback_data"`
		} `json:"inline_keyboard"`
	}
	if len(sent.markups) == 0 || sent.markups[len(sent.markups)-1] == "" {
		t.Fatalf("last message has no buttons: %v", sent.text)
	}
	if err := json.Unmarshal([]byte(sent.markups[len(sent.markups)-1]), &markup); err != nil {
		t.Fatal(err)
	}
	return markup.Keyboard
}

func press(chatID int64, chatType, data string) Update {
	msg := &CallbackMessage{MessageID: 42}
	msg.Chat.ID, msg.Chat.Type = chatID, chatType
	return Update{CallbackQuery: &CallbackQuery{ID: "cb", Message: msg, Data: data}}
}

func confirmData(t *testing.T, sent *sentMessages) (confirm, cancel string) {
	t.Helper()
	rows := lastButtons(t, sent)
	if len(rows) != 1 || len(rows[0]) != 2 || !strings.HasPrefix(rows[0][0].Data, "c:") || !strings.HasPrefix(rows[0][1].Data, "x:") {
		t.Fatalf("preview buttons = %+v", rows)
	}
	return rows[0][0].Data, rows[0][1].Data
}

func TestTradeCommandPreviewsAndConfirmsOnce(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent, _ := newTradeBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/close btcusdt 50%"))
	if len(cmds.executed) != 0 {
		t.Fatal("a typed command placed an order")
	}
	if len(cmds.previews) != 1 || cmds.previews[0].Symbol != "BTCUSDT" || cmds.previews[0].Percent != 50 || cmds.previews[0].Owner != "user_1" {
		t.Fatalf("previews = %+v", cmds.previews)
	}
	if !strings.HasPrefix(sent.last(), "⚠️ XÁC NHẬN ĐÓNG 50% BTCUSDT LONG 10x") {
		t.Errorf("preview text = %q", sent.last())
	}
	confirm, _ := confirmData(t, sent)

	bot.HandleUpdate(ctx, press(555, "private", confirm))
	bot.HandleUpdate(ctx, press(555, "private", confirm))
	if len(cmds.executed) != 1 {
		t.Fatalf("executed %d times, want once", len(cmds.executed))
	}
	if a := cmds.executed[0]; a.PositionID != "pos-1" || a.Percent != 50 {
		t.Errorf("executed %+v, want the previewed position and percent", a)
	}
	token := strings.TrimPrefix(confirm, "c:")
	if cmds.orderIDs[0] != "tg-"+token+"-c" || len(cmds.orderIDs[0]) > 36 {
		t.Errorf("client order id = %q", cmds.orderIDs[0])
	}
	if len(sent.edits) != 1 || !strings.HasPrefix(sent.edits[0], "✅ Đã đóng 0.001 BTCUSDT @ 64,010") {
		t.Errorf("edits = %q", sent.edits)
	}
	if sent.answers != 2 {
		t.Errorf("answered %d presses, want 2", sent.answers)
	}
}

func TestTradeCancelExpiryAndForeignPresses(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent, mr := newTradeBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/sl BTCUSDT 58000"))
	confirm, cancel := confirmData(t, sent)
	bot.HandleUpdate(ctx, press(555, "private", cancel))
	bot.HandleUpdate(ctx, press(555, "private", confirm))
	if len(cmds.executed) != 0 || len(sent.edits) != 1 || sent.edits[0] != msgCancel {
		t.Fatalf("after cancel: executed %v, edits %q", cmds.executed, sent.edits)
	}

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/tp BTCUSDT off"))
	confirm, _ = confirmData(t, sent)
	mr.FastForward(PendingTTL + 1)
	bot.HandleUpdate(ctx, press(555, "private", confirm))
	if len(cmds.executed) != 0 {
		t.Fatal("an expired preview executed")
	}

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/long BTCUSDT 100 5"))
	confirm, _ = confirmData(t, sent)
	bot.HandleUpdate(ctx, press(999, "private", confirm))
	if len(cmds.executed) != 0 {
		t.Fatal("a press from another chat executed")
	}
}

func TestTradeConfirmAfterUnlinkPlacesNothing(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent, _ := newTradeBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/close BTCUSDT"))
	confirm, _ := confirmData(t, sent)
	cmds.unlinked = true
	bot.HandleUpdate(ctx, press(555, "private", confirm))
	if len(cmds.executed) != 0 || sent.last() != msgNotLinked {
		t.Fatalf("executed %v, last reply %q", cmds.executed, sent.last())
	}
}

func TestTradeRefusalsUsageAndGroups(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent, _ := newTradeBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/sl BTCUSDT"))
	if sent.last() != tradeUsage["sl"] {
		t.Errorf("usage = %q", sent.last())
	}
	bot.HandleUpdate(ctx, startUpdate(555, "group", "/close BTCUSDT"))
	if sent.last() != msgPrivate || len(cmds.previews) != 0 {
		t.Errorf("group got %q, previews %v", sent.last(), cmds.previews)
	}

	cmds.previewErr = Refusal("Không có vị thế XRPUSDT nào đang mở.")
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/close XRPUSDT"))
	if sent.last() != "Không có vị thế XRPUSDT nào đang mở." || sent.markups[len(sent.markups)-1] != "" {
		t.Errorf("refusal = %q with markup %q", sent.last(), sent.markups[len(sent.markups)-1])
	}
	cmds.previewErr = ErrFeatureOff
	bot.HandleUpdate(ctx, startUpdate(555, "private", "/long BTCUSDT 100"))
	if sent.last() != msgFuturesOff {
		t.Errorf("feature off = %q", sent.last())
	}
}

func TestTradeExecutionRefusalShowsInTheEdit(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent, _ := newTradeBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/close BTCUSDT"))
	confirm, _ := confirmData(t, sent)
	cmds.execErr = Refusal("Vị thế BTCUSDT đã thay đổi. Gửi lại lệnh để xem số liệu mới.")
	bot.HandleUpdate(ctx, press(555, "private", confirm))
	if len(sent.edits) != 1 || sent.edits[0] != "✖️ Vị thế BTCUSDT đã thay đổi. Gửi lại lệnh để xem số liệu mới." {
		t.Errorf("edits = %q", sent.edits)
	}
}

func TestPositionsCloseButtons(t *testing.T) {
	ctx := context.Background()
	bot, cmds, sent, _ := newTradeBot(t)

	bot.HandleUpdate(ctx, startUpdate(555, "private", "/positions"))
	rows := lastButtons(t, sent)
	if len(rows) != 2 || len(rows[0]) != 3 || rows[0][0].Data != "k:25:HBARUSDT" || rows[1][2].Data != "k:100:BTCUSDT" {
		t.Fatalf("position buttons = %+v", rows)
	}
	bot.HandleUpdate(ctx, press(555, "private", rows[0][1].Data))
	if len(cmds.previews) != 1 || cmds.previews[0].Symbol != "HBARUSDT" || cmds.previews[0].Percent != 50 || len(cmds.executed) != 0 {
		t.Fatalf("a close button previewed %+v, executed %v", cmds.previews, cmds.executed)
	}
	confirmData(t, sent)
}

func TestParseTrade(t *testing.T) {
	tests := []struct {
		name string
		args string
		ok   bool
		want TradeAction
	}{
		{"close", "btcusdt", true, TradeAction{Kind: TradeClose, Symbol: "BTCUSDT", Percent: 100}},
		{"close", "BTCUSDT 25%", true, TradeAction{Kind: TradeClose, Symbol: "BTCUSDT", Percent: 25}},
		{"close", "BTCUSDT 0", false, TradeAction{}},
		{"close", "BTCUSDT 101", false, TradeAction{}},
		{"close", "BTCUSDT 50 extra", false, TradeAction{}},
		{"close", "", false, TradeAction{}},
		{"sl", "BTCUSDT 58000.5", true, TradeAction{Kind: TradeStopLoss, Symbol: "BTCUSDT", Price: "58000.5"}},
		{"tp", "BTCUSDT OFF", true, TradeAction{Kind: TradeTakeProfit, Symbol: "BTCUSDT", Off: true}},
		{"sl", "BTCUSDT -1", false, TradeAction{}},
		{"sl", "BTCUSDT 58,000", false, TradeAction{}},
		{"long", "BTCUSDT 100", true, TradeAction{Kind: TradeOpen, Symbol: "BTCUSDT", Side: "LONG", Margin: "100"}},
		{"short", "BTCUSDT 100 5x", true, TradeAction{Kind: TradeOpen, Symbol: "BTCUSDT", Side: "SHORT", Margin: "100", Leverage: 5}},
		{"long", "BTCUSDT 0", false, TradeAction{}},
		{"long", "BTCUSDT 100 0", false, TradeAction{}},
		{"long", "BTCUSDT 100 126", false, TradeAction{}},
	}
	for _, tt := range tests {
		got, ok := parseTrade(tt.name, strings.Fields(tt.args))
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("parseTrade(%s %q) = %+v, %v; want %+v, %v", tt.name, tt.args, got, ok, tt.want, tt.ok)
		}
	}
}

func TestFormatTradePreviewAndResult(t *testing.T) {
	closeAll := FormatTradePreview(TradeAction{Kind: TradeClose, Symbol: "ETHUSDT", Percent: 90},
		TradePreview{Side: "LONG", Leverage: 3, Quantity: "2", PositionQty: "2", Mark: "3000", ClosesAll: true, Bot: true})
	for _, part := range []string{"ĐÓNG TOÀN BỘ ETHUSDT", "dưới khối lượng tối thiểu", "🤖 Vị thế của bot", "PnL hiện tại n/a", "Hết hạn sau 2 phút."} {
		if !strings.Contains(closeAll, part) {
			t.Errorf("close preview lacks %q:\n%s", part, closeAll)
		}
	}
	move := FormatTradePreview(TradeAction{Kind: TradeTakeProfit, Symbol: "BTCUSDT", Price: "70000"},
		TradePreview{Side: "LONG", Leverage: 10, Current: "68000", Mark: "64000"})
	if !strings.Contains(move, "XÁC NHẬN CHỐT LỜI BTCUSDT") || !strings.Contains(move, "Dời 68,000 → 70,000") {
		t.Errorf("tp preview:\n%s", move)
	}
	if got := FormatTradeResult(TradeAction{Kind: TradeStopLoss, Symbol: "BTCUSDT"}, TradeResult{Canceled: true}); got != "✅ Đã huỷ lệnh Cắt lỗ BTCUSDT." {
		t.Errorf("cancel result = %q", got)
	}
	if got := FormatTradeResult(TradeAction{Kind: TradeOpen, Side: "SHORT", Symbol: "BTCUSDT"},
		TradeResult{Quantity: "0.007", Price: "64000", Leverage: 5}); got != "✅ Đã mở SHORT 0.007 BTCUSDT @ 64,000 · 5x" {
		t.Errorf("open result = %q", got)
	}
}
