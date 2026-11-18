package store

import (
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
)

func TestRecordFromEventCarriesEntryContext(t *testing.T) {
	bb, vol := 1.25, 1.5
	ev := &crossover.Event{
		EventID: "sha256:ab", Symbol: "BTCUSDT", Timeframe: "15m", Direction: "UP", ConfirmClose: 1.3,
		ConfirmCandleOpenTime: "2026-11-18T10:15:00Z", CrossCandleOpenTime: "2026-11-18T10:00:00Z",
		DetectedAt: "2026-11-18T10:30:01Z", BBMiddle: &bb, VolumeRatio: &vol,
	}
	rec, err := recordFromEvent(ev)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Details[DetailBBMiddle] != "1.25" || rec.Details[DetailVolumeRatio] != 1.5 {
		t.Errorf("details = %v, want bbMiddle \"1.25\" and volumeRatio 1.5", rec.Details)
	}

	ev.BBMiddle, ev.VolumeRatio = nil, nil
	if rec, err = recordFromEvent(ev); err != nil || len(rec.Details) != 0 {
		t.Errorf("short series: details = %v, err %v, want empty", rec.Details, err)
	}
}
