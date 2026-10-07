package paperfutures

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// Tier is one notional tier of a symbol's leverage brackets. A position whose notional n
// satisfies NotionalFloor <= n < NotionalCap is in this tier: it may use at most MaxLeverage,
// and its maintenance margin is n × MaintMarginRate − MaintAmount.
type Tier struct {
	NotionalFloor   decimal.Decimal
	NotionalCap     decimal.Decimal
	MaintMarginRate decimal.Decimal
	MaintAmount     decimal.Decimal
	MaxLeverage     int
}

// BracketSource says where a symbol's tiers came from, so the rules response can say it too.
type BracketSource string

const (
	// SourceLive is the worker's daily refresh from Binance's public brackets table.
	SourceLive BracketSource = "LIVE"
	// SourceSnapshot is the committed snapshot, used before the first refresh stores a row.
	SourceSnapshot BracketSource = "SNAPSHOT"
	// SourceFallback is the conservative table for a symbol in neither.
	SourceFallback BracketSource = "FALLBACK"
)

// Brackets is a symbol's resolved tiers.
type Brackets struct {
	Tiers  []Tier
	Source BracketSource
	// UpdatedAt is when the tiers were fetched; the zero time for the fallback.
	UpdatedAt time.Time
}

// MaxLeverage is the highest leverage any position on the symbol may use: the first tier's.
func (b Brackets) MaxLeverage() int {
	if len(b.Tiers) == 0 {
		return 1
	}
	return b.Tiers[0].MaxLeverage
}

// TierFor returns the tier a position of the given notional falls in. A notional at or past
// the last cap is past every tier and returns false: no leverage may open it.
func (b Brackets) TierFor(notional decimal.Decimal) (Tier, bool) {
	for _, tier := range b.Tiers {
		if notional.LessThan(tier.NotionalCap) {
			return tier, true
		}
	}
	return Tier{}, false
}

// ErrInvalidTiers wraps every reason ValidateTiers refuses a table.
var ErrInvalidTiers = errors.New("invalid leverage tiers")

// ValidateTiers checks that tiers can be trusted to compute a maintenance margin:
//
//   - at least one tier, the first starting at notional 0 with maintenance amount 0;
//   - every tier non-empty (floor < cap) and starting where the previous one ended;
//   - maintenance rates in (0, 1) and leverage at least 1, never increasing with notional;
//   - each maintenance amount exactly cum[i-1] + floor[i] × (rate[i] − rate[i-1]), which is
//     what makes maintenance margin continuous at every boundary. Binance's whole table met
//     this exactly on 2026-10-07, so there is no tolerance: a mismatch means a changed format.
//
// The worker refuses a refreshed symbol that fails and keeps its last good tiers.
func ValidateTiers(tiers []Tier) error {
	if len(tiers) == 0 {
		return fmt.Errorf("%w: no tiers", ErrInvalidTiers)
	}
	one := decimal.NewFromInt(1)
	for i, tier := range tiers {
		if !tier.NotionalFloor.LessThan(tier.NotionalCap) {
			return fmt.Errorf("%w: tier %d floor %s is not below its cap %s",
				ErrInvalidTiers, i+1, tier.NotionalFloor, tier.NotionalCap)
		}
		if !tier.MaintMarginRate.IsPositive() || !tier.MaintMarginRate.LessThan(one) {
			return fmt.Errorf("%w: tier %d maintenance rate %s is outside (0, 1)",
				ErrInvalidTiers, i+1, tier.MaintMarginRate)
		}
		if tier.MaxLeverage < 1 {
			return fmt.Errorf("%w: tier %d leverage %d is below 1", ErrInvalidTiers, i+1, tier.MaxLeverage)
		}
		if i == 0 {
			if !tier.NotionalFloor.IsZero() || !tier.MaintAmount.IsZero() {
				return fmt.Errorf("%w: the first tier must start at 0 with no maintenance amount", ErrInvalidTiers)
			}
			continue
		}
		prev := tiers[i-1]
		if !tier.NotionalFloor.Equal(prev.NotionalCap) {
			return fmt.Errorf("%w: tier %d starts at %s but tier %d ends at %s",
				ErrInvalidTiers, i+1, tier.NotionalFloor, i, prev.NotionalCap)
		}
		if tier.MaxLeverage > prev.MaxLeverage {
			return fmt.Errorf("%w: tier %d allows %dx, more than tier %d's %dx",
				ErrInvalidTiers, i+1, tier.MaxLeverage, i, prev.MaxLeverage)
		}
		want := prev.MaintAmount.Add(tier.NotionalFloor.Mul(tier.MaintMarginRate.Sub(prev.MaintMarginRate)))
		if !tier.MaintAmount.Equal(want) {
			return fmt.Errorf("%w: tier %d maintenance amount %s, want %s",
				ErrInvalidTiers, i+1, tier.MaintAmount, want)
		}
	}
	return nil
}

// tierJSON is the stored and snapshot form of a tier. Every number is a decimal string, so a
// tier read back is exactly the tier written; JSON floats would round on the way in.
type tierJSON struct {
	NotionalFloor   string `json:"notionalFloor"`
	NotionalCap     string `json:"notionalCap"`
	MaintMarginRate string `json:"maintMarginRate"`
	MaintAmount     string `json:"maintAmount"`
	MaxLeverage     int    `json:"maxLeverage"`
}

// EncodeTiers renders tiers for futures_symbols.brackets.
func EncodeTiers(tiers []Tier) ([]byte, error) {
	out := make([]tierJSON, len(tiers))
	for i, tier := range tiers {
		out[i] = tierJSON{
			NotionalFloor:   tier.NotionalFloor.String(),
			NotionalCap:     tier.NotionalCap.String(),
			MaintMarginRate: tier.MaintMarginRate.String(),
			MaintAmount:     tier.MaintAmount.String(),
			MaxLeverage:     tier.MaxLeverage,
		}
	}
	return json.Marshal(out)
}

// DecodeTiers reads tiers written by EncodeTiers and validates them, so a row edited by hand
// or written by an older version is refused rather than trusted.
func DecodeTiers(payload []byte) ([]Tier, error) {
	var raw []tierJSON
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidTiers, err)
	}
	tiers := make([]Tier, len(raw))
	for i, r := range raw {
		values := [4]string{r.NotionalFloor, r.NotionalCap, r.MaintMarginRate, r.MaintAmount}
		var parsed [4]decimal.Decimal
		for j, v := range values {
			d, err := decimal.NewFromString(v)
			if err != nil {
				return nil, fmt.Errorf("%w: tier %d: %w", ErrInvalidTiers, i+1, err)
			}
			parsed[j] = d
		}
		tiers[i] = Tier{
			NotionalFloor: parsed[0], NotionalCap: parsed[1],
			MaintMarginRate: parsed[2], MaintAmount: parsed[3],
			MaxLeverage: r.MaxLeverage,
		}
	}
	if err := ValidateTiers(tiers); err != nil {
		return nil, err
	}
	return tiers, nil
}

// snapshotJSON is the committed snapshot's shape.
type snapshotJSON struct {
	AsOf    string                `json:"asOf"`
	Source  string                `json:"source"`
	Symbols map[string][]tierJSON `json:"symbols"`
}

//go:embed snapshot.json
var snapshotPayload []byte

// snapshot is the parsed committed snapshot, loaded once.
var snapshot = mustLoadSnapshot(snapshotPayload)

type loadedSnapshot struct {
	asOf    time.Time
	symbols map[string][]Tier
}

// mustLoadSnapshot parses the embedded snapshot. It panics at init on a malformed file, which
// a unit test runs, so a bad snapshot fails the build rather than a deploy.
func mustLoadSnapshot(payload []byte) loadedSnapshot {
	out, err := loadSnapshot(payload)
	if err != nil {
		panic(fmt.Sprintf("paperfutures: embedded bracket snapshot: %v", err))
	}
	return out
}

func loadSnapshot(payload []byte) (loadedSnapshot, error) {
	var raw snapshotJSON
	if err := json.Unmarshal(payload, &raw); err != nil {
		return loadedSnapshot{}, err
	}
	asOf, err := time.Parse(time.DateOnly, raw.AsOf)
	if err != nil {
		return loadedSnapshot{}, fmt.Errorf("asOf: %w", err)
	}
	out := loadedSnapshot{asOf: asOf, symbols: make(map[string][]Tier, len(raw.Symbols))}
	for symbol, tiers := range raw.Symbols {
		encoded, err := json.Marshal(tiers)
		if err != nil {
			return loadedSnapshot{}, err
		}
		decoded, err := DecodeTiers(encoded)
		if err != nil {
			return loadedSnapshot{}, fmt.Errorf("%s: %w", symbol, err)
		}
		out.symbols[symbol] = decoded
	}
	return out, nil
}

// EncodeSnapshot renders the committed snapshot file from fetched tiers, for the generator.
func EncodeSnapshot(asOf time.Time, source string, symbols map[string][]Tier) ([]byte, error) {
	out := snapshotJSON{AsOf: asOf.UTC().Format(time.DateOnly), Source: source, Symbols: map[string][]tierJSON{}}
	for symbol, tiers := range symbols {
		if err := ValidateTiers(tiers); err != nil {
			return nil, fmt.Errorf("%s: %w", symbol, err)
		}
		encoded, err := EncodeTiers(tiers)
		if err != nil {
			return nil, err
		}
		var raw []tierJSON
		if err := json.Unmarshal(encoded, &raw); err != nil {
			return nil, err
		}
		out.Symbols[symbol] = raw
	}
	return json.MarshalIndent(out, "", " ")
}

// fallbackTiers is the table for a symbol in neither the stored refresh nor the snapshot: a
// listing too new for both. It is deliberately harsher than any real table: 20× at most, a
// small first tier, and a steep climb, so a guess can only liquidate earlier than Binance would,
// never later.
var fallbackTiers = []Tier{
	{NotionalFloor: decimal.Zero, NotionalCap: decimal.NewFromInt(5_000), MaintMarginRate: decimal.RequireFromString("0.025"), MaintAmount: decimal.Zero, MaxLeverage: 20},
	{NotionalFloor: decimal.NewFromInt(5_000), NotionalCap: decimal.NewFromInt(25_000), MaintMarginRate: decimal.RequireFromString("0.05"), MaintAmount: decimal.NewFromInt(125), MaxLeverage: 10},
	{NotionalFloor: decimal.NewFromInt(25_000), NotionalCap: decimal.NewFromInt(100_000), MaintMarginRate: decimal.RequireFromString("0.1"), MaintAmount: decimal.NewFromInt(1_375), MaxLeverage: 5},
	{NotionalFloor: decimal.NewFromInt(100_000), NotionalCap: decimal.NewFromInt(250_000), MaintMarginRate: decimal.RequireFromString("0.25"), MaintAmount: decimal.NewFromInt(16_375), MaxLeverage: 2},
}

// ResolveBrackets picks a symbol's tiers in the design's order: the stored refresh when it
// holds valid tiers, else the snapshot, else the fallback. stored is the raw
// futures_symbols.brackets value (nil when NULL) and storedAt its brackets_updated_at.
func ResolveBrackets(symbol string, stored []byte, storedAt time.Time) Brackets {
	if len(stored) > 0 {
		if tiers, err := DecodeTiers(stored); err == nil {
			return Brackets{Tiers: tiers, Source: SourceLive, UpdatedAt: storedAt}
		}
	}
	if tiers, ok := snapshot.symbols[symbol]; ok {
		return Brackets{Tiers: tiers, Source: SourceSnapshot, UpdatedAt: snapshot.asOf}
	}
	return Brackets{Tiers: fallbackTiers, Source: SourceFallback}
}

// TiersFromBinance converts tiers as the transport decoded them. Validation is separate, so
// the caller decides what a refused symbol costs.
func TiersFromBinance(raw []binance.BracketTier) []Tier {
	tiers := make([]Tier, len(raw))
	for i, t := range raw {
		tiers[i] = Tier{
			NotionalFloor:   t.NotionalFloor,
			NotionalCap:     t.NotionalCap,
			MaintMarginRate: t.MaintMarginRate,
			MaintAmount:     t.MaintAmount,
			MaxLeverage:     t.MaxLeverage,
		}
	}
	return tiers
}
