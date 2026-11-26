package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrFeatureOff is what a CommandSource returns when the server has the feature behind a
// command switched off (paper futures or the signal bot).
var ErrFeatureOff = errors.New("feature switched off")

// CommandSource answers the chat commands of a linked user. Amounts are decimal strings, as
// elsewhere in the paper engine; the bot only formats them.
type CommandSource interface {
	// UserForChat returns the user a private chat is linked to, or "" when none.
	UserForChat(ctx context.Context, chatID int64) (string, error)
	Positions(ctx context.Context, userID string) ([]PositionLine, error)
	PnL(ctx context.Context, userID string) (PnLReport, error)
	Bot(ctx context.Context, userID string) (BotReport, error)
	SetBotEnabled(ctx context.Context, userID string, enabled bool) (BotReport, error)
	// PreviewTrade checks an action against the account now and describes it; it records the
	// targeted position in a.PositionID and normalises a.Symbol. It changes nothing.
	PreviewTrade(ctx context.Context, userID string, a *TradeAction) (TradePreview, error)
	// ExecuteTrade carries out a confirmed action, placing any order under clientOrderID. A
	// position that is no longer a.PositionID is a Refusal.
	ExecuteTrade(ctx context.Context, userID string, a TradeAction, clientOrderID string) (TradeResult, error)
}

// PositionLine is one open futures position. Mark, UnrealizedPnl and ROE are "" when the
// mark price is stale. ROE is a fraction.
type PositionLine struct {
	Symbol, Side                              string
	Leverage                                  int
	Quantity, Entry, Mark, UnrealizedPnl, ROE string
	Bot                                       bool
}

// PnLPeriod is the futures PnL since the start of a period; Fraction is "" when the period
// started with no equity.
type PnLPeriod struct{ PnL, Fraction string }

// PnLReport is the futures wallet's PnL and, when the bot is on the server, the bot's.
type PnLReport struct {
	NoWallet           bool
	Total              string
	Today, Week, Month PnLPeriod
	Stale              bool
	Bot                *BotPnL
}

// BotPnL is the signal bot's result: net realized PnL of its closed trades (after fees,
// without funding) and the marked unrealized PnL of its open positions.
type BotPnL struct {
	Realized, Unrealized string
	Open, Trades, Wins   int
}

// BotReport is the signal bot's configuration and how many positions it holds.
type BotReport struct {
	Enabled                      bool
	Timeframe, MarginUSDT        string
	Leverage, MaxPositions, Open int
	StopLossPct, TakeProfitPct   string
}

// Command is one entry of the bot's "/" menu.
type Command struct{ Name, Description string }

// Commands is the "/" menu registered with setMyCommands and listed by /help.
var Commands = []Command{
	{"pnl", "PnL futures hôm nay, 7 ngày, 30 ngày và của bot"},
	{"positions", "Các vị thế futures đang mở"},
	{"bot", "Trạng thái bot; /bot on hoặc /bot off để bật/tắt"},
	{"close", "Đóng vị thế: /close SYMBOL [phần trăm]"},
	{"sl", "Cắt lỗ: /sl SYMBOL GIÁ hoặc off"},
	{"tp", "Chốt lời: /tp SYMBOL GIÁ hoặc off"},
	{"long", "Mở long: /long SYMBOL KÝ_QUỸ [ĐÒN_BẨY]"},
	{"short", "Mở short: /short SYMBOL KÝ_QUỸ [ĐÒN_BẨY]"},
	{"help", "Danh sách lệnh"},
}

const (
	msgNotLinked  = "Chat này chưa liên kết tài khoản. Mở trang Cài đặt Telegram trên Trade-for-Life và bấm Liên kết ngay."
	msgPrivate    = "Vui lòng nhắn tin trực tiếp với tôi để dùng lệnh này."
	msgFailed     = "Không lấy được dữ liệu lúc này. Vui lòng thử lại sau."
	msgFuturesOff = "Giao dịch futures giả lập đang tắt trên máy chủ."
	msgBotOff     = "Bot tín hiệu đang tắt trên máy chủ."
)

// commandName returns the command of a message ("/pnl@MyBot args" → "pnl") and its
// arguments, or "" when the text is not a command.
func commandName(text string) (string, []string) {
	parts := strings.Fields(text)
	if len(parts) == 0 || !strings.HasPrefix(parts[0], "/") {
		return "", nil
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(parts[0], "/"), "@")
	return strings.ToLower(name), parts[1:]
}

// FormatHelp lists the commands.
func FormatHelp() string {
	var b strings.Builder
	b.WriteString("📖 CÁC LỆNH\n")
	for _, c := range Commands {
		fmt.Fprintf(&b, "\n/%s — %s", c.Name, c.Description)
	}
	return b.String()
}

// FormatPositions renders the open positions, the bot's marked with 🤖.
//
//	📊 VỊ THẾ ĐANG MỞ (1)
//
//	🤖 HBARUSDT LONG 3x
//	KL 4,516 · Vào 0.06646 · Mark 0.06655
//	PnL +0.41 USDT (+0.41%)
func FormatPositions(lines []PositionLine) string {
	if len(lines) == 0 {
		return "📊 Không có vị thế futures nào đang mở."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📊 VỊ THẾ ĐANG MỞ (%d)", len(lines))
	for _, p := range lines {
		tag := ""
		if p.Bot {
			tag = "🤖 "
		}
		fmt.Fprintf(&b, "\n\n%s%s %s %dx\n", tag, p.Symbol, p.Side, p.Leverage)
		fmt.Fprintf(&b, "KL %s · Vào %s · Mark %s\n", plainAmount(p.Quantity), plainAmount(p.Entry), displayOrNA(p.Mark, plainAmount))
		if p.UnrealizedPnl == "" {
			b.WriteString("PnL n/a (giá mark cũ)")
		} else {
			fmt.Fprintf(&b, "PnL %s USDT (%s)", signedAmount(p.UnrealizedPnl), signedPercent(p.ROE))
		}
	}
	return b.String()
}

// FormatPnL renders the futures PnL by period and the bot's result.
//
//	💰 PNL FUTURES (giả lập)
//
//	Hôm nay: +12.40 USDT (+0.12%)
//	7 ngày: +85.10 USDT (+0.80%)
//	30 ngày: -20.33 USDT (-0.19%)
//	Tổng: +0.12 USDT
//
//	🤖 BOT
//	Đã chốt: +31.20 USDT (9 lệnh, thắng 56%)
//	Đang mở: +4.12 USDT (1 vị thế)
func FormatPnL(r PnLReport) string {
	if r.NoWallet {
		return "💰 Bạn chưa có ví futures. Mở trang futures trên Trade-for-Life và chuyển USDT để bắt đầu."
	}
	var b strings.Builder
	b.WriteString("💰 PNL FUTURES (giả lập)\n\n")
	for _, p := range []struct {
		label string
		pnl   PnLPeriod
	}{{"Hôm nay", r.Today}, {"7 ngày", r.Week}, {"30 ngày", r.Month}} {
		fmt.Fprintf(&b, "%s: %s USDT", p.label, signedAmount(p.pnl.PnL))
		if p.pnl.Fraction != "" {
			fmt.Fprintf(&b, " (%s)", signedPercent(p.pnl.Fraction))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Tổng: %s USDT", signedAmount(r.Total))
	if r.Stale {
		b.WriteString("\n(một số giá mark đã cũ)")
	}
	if r.Bot != nil {
		b.WriteString("\n\n🤖 BOT\n")
		fmt.Fprintf(&b, "Đã chốt: %s USDT (%d lệnh", signedAmount(r.Bot.Realized), r.Bot.Trades)
		if r.Bot.Trades > 0 {
			fmt.Fprintf(&b, ", thắng %d%%", r.Bot.Wins*100/r.Bot.Trades)
		}
		fmt.Fprintf(&b, ")\nĐang mở: %s USDT (%d vị thế)", signedAmount(r.Bot.Unrealized), r.Bot.Open)
	}
	b.WriteString("\n\nNgày tính từ 00:00 UTC. Chuyển tiền không tính là lãi.")
	return b.String()
}

// FormatBot renders the bot's state.
//
//	🤖 BOT: ĐANG BẬT
//
//	Khung: 4H · Ký quỹ 100 USDT · 3x
//	Tối đa 5 vị thế · Cắt lỗ 2% · Chốt lời 4%
//	Đang giữ: 1 vị thế
//
//	/bot off để tắt.
func FormatBot(r BotReport) string {
	state, hint := "ĐANG TẮT", "/bot on để bật."
	if r.Enabled {
		state, hint = "ĐANG BẬT", "/bot off để tắt."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🤖 BOT: %s\n\n", state)
	fmt.Fprintf(&b, "Khung: %s · Ký quỹ %s USDT · %dx\n", strings.ToUpper(r.Timeframe), plainAmount(r.MarginUSDT), r.Leverage)
	fmt.Fprintf(&b, "Tối đa %d vị thế · Cắt lỗ %s%% · Chốt lời %s%%\n", r.MaxPositions, r.StopLossPct, r.TakeProfitPct)
	fmt.Fprintf(&b, "Đang giữ: %d vị thế\n\n%s", r.Open, hint)
	return b.String()
}

// handleCommand answers a chat command other than /start. It reports whether it handled
// the text.
func (b *Bot) handleCommand(ctx context.Context, chatID int64, private bool, text string) bool {
	name, args := commandName(text)
	switch name {
	case "help":
		b.reply(ctx, chatID, FormatHelp())
		return true
	case "close", "sl", "tp", "long", "short":
		return b.handleTrade(ctx, chatID, private, name, args)
	case "pnl", "positions", "bot":
	default:
		return false
	}
	if b.commands == nil {
		return false
	}
	userID, ok := b.owner(ctx, chatID, private, name)
	if !ok {
		return true
	}

	var (
		text2 string
		err   error
		rows  [][]Button
	)
	switch name {
	case "pnl":
		var r PnLReport
		if r, err = b.commands.PnL(ctx, userID); err == nil {
			text2 = FormatPnL(r)
		}
	case "positions":
		var lines []PositionLine
		if lines, err = b.commands.Positions(ctx, userID); err == nil {
			text2 = FormatPositions(lines)
			if b.pending != nil {
				rows = closeButtons(lines)
			}
		}
	case "bot":
		var r BotReport
		switch strings.ToLower(strings.Join(args, " ")) {
		case "":
			r, err = b.commands.Bot(ctx, userID)
		case "on":
			r, err = b.commands.SetBotEnabled(ctx, userID, true)
		case "off":
			r, err = b.commands.SetBotEnabled(ctx, userID, false)
		default:
			b.reply(ctx, chatID, "Dùng /bot, /bot on hoặc /bot off.")
			return true
		}
		if err == nil {
			text2 = FormatBot(r)
			if len(args) > 0 {
				b.logger.Info("telegram.bot.toggled", "user_id", userID, "enabled", r.Enabled)
			}
		}
	}
	switch {
	case errors.Is(err, ErrFeatureOff) && name == "bot":
		text2 = msgBotOff
	case errors.Is(err, ErrFeatureOff):
		text2 = msgFuturesOff
	case err != nil:
		b.logger.Warn("telegram.bot.command_failed", "command", name, "user_id", userID, "error", err.Error())
		text2 = msgFailed
	}
	if err == nil && len(rows) > 0 {
		sendErr := b.client.SendMessageWithButtons(ctx, chatID, text2, rows)
		if sendErr == nil {
			return true
		}
		// The read command must not regress over its buttons: fall back to plain text.
		b.logger.Warn("telegram.bot.send_failed", "reason", "positions_buttons", "error", sendErr.Error())
	}
	b.reply(ctx, chatID, text2)
	return true
}

// owner returns the user a chat is linked to. Account data and actions never go to a group,
// where others could read or press them; it replies and returns false when there is no owner.
func (b *Bot) owner(ctx context.Context, chatID int64, private bool, command string) (string, bool) {
	if !private {
		b.reply(ctx, chatID, msgPrivate)
		return "", false
	}
	userID, err := b.commands.UserForChat(ctx, chatID)
	if err != nil {
		b.logger.Warn("telegram.bot.command_failed", "command", command, "error", err.Error())
		b.reply(ctx, chatID, msgFailed)
		return "", false
	}
	if userID == "" {
		b.reply(ctx, chatID, msgNotLinked)
		return "", false
	}
	return userID, true
}

// closeButtons puts "close 25% / 50% / 100%" under each position of /positions.
func closeButtons(lines []PositionLine) [][]Button {
	rows := make([][]Button, len(lines))
	for i, p := range lines {
		for _, pct := range []int{25, 50, 100} {
			text := fmt.Sprintf("%d%%", pct)
			if pct == 25 {
				text = "Đóng " + p.Symbol + " 25%"
			}
			rows[i] = append(rows[i], Button{Text: text, Data: fmt.Sprintf("k:%d:%s", pct, p.Symbol)})
		}
	}
	return rows
}

func (b *Bot) reply(ctx context.Context, chatID int64, text string) {
	if err := b.client.SendMessage(ctx, chatID, text); err != nil {
		b.logger.Warn("telegram.bot.send_failed", "reason", "command_reply", "error", err.Error())
	}
}

// signedPercent renders a fraction as a signed percent with two decimals: 0.0123 → +1.23%.
// The float is display-only.
func signedPercent(fraction string) string {
	f, err := strconv.ParseFloat(fraction, 64)
	if err != nil {
		return fraction
	}
	return signedAmount(strconv.FormatFloat(f*100, 'f', -1, 64)) + "%"
}

// plainAmount groups a decimal string and drops trailing zeros: "4516.000" → "4,516",
// "0.0015" → "0.0015". The float is display-only.
func plainAmount(s string) string {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	out := strconv.FormatFloat(f, 'f', -1, 64)
	if neg := strings.HasPrefix(out, "-"); neg {
		return "-" + groupThousands(out[1:])
	}
	return groupThousands(out)
}

func displayOrNA(s string, f func(string) string) string {
	if s == "" {
		return "n/a"
	}
	return f(s)
}
