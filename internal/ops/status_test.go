package ops

import (
	"strings"
	"testing"
	"time"
)

func TestAbsentMetricsAndDailyMeter(t *testing.T) {
	s := Status{Now: time.Now(), Database: "/missing/test.sqlite"}
	if !strings.Contains(Business(t.Context(), s), "API 名单 · 不可用") || kb("/missing/file", "VmRSS:") != -1 || disk(s.Database) != Unknown {
		t.Fatal("missing data rendered as zero")
	}
	var m Meter
	d := time.Date(2030, 1, 1, 15, 59, 0, 0, time.UTC)
	m.Count(d, 8, 5)
	if n, err := m.Count(d.Add(time.Minute), 1, 0); n != 1 || err != 0 {
		t.Fatal(n, err)
	}
}
