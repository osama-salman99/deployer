package deployer

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The last 7 days are the owner's days, the 7 before are counted apart, and the
// typical push is split into where its time went.
func TestWeekCountsTheOwnersDaysAndTheWeekBefore(t *testing.T) {
	ams, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Skip("no zone data")
	}
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, ams)
	at := func(day, hour, minute int) int64 { return time.Date(2026, 11, day, hour, minute, 0, 0, ams).Unix() }
	live := func(t int64, total, q, b, d float64) PushMetric {
		return PushMetric{At: t, Outcome: "live", TotalSec: total, QueueSec: q, BuildSec: b, DeploySec: d}
	}
	pushes := []PushMetric{
		live(at(16, 23, 30), 60, 10, 40, 10), // late on the 16th in Amsterdam, already the 17th in some zones: the 16th
		live(at(17, 0, 30), 60, 10, 40, 10),  // just after midnight: today
		live(at(17, 9, 0), 60, 10, 40, 10),
		{At: at(15, 12, 0), Outcome: "build_failed"},
		live(at(11, 12, 0), 60, 10, 40, 10), // 6 days ago: the first of the 7
		live(at(10, 23, 0), 90, 30, 50, 10), // 7 days ago: the week before
		live(at(4, 12, 0), 120, 60, 50, 10),
		live(at(3, 23, 59), 999, 0, 0, 0), // 14 days ago: counted nowhere
	}
	wk := weekOf(pushes, now, ams)
	if len(wk.Days) != 7 {
		t.Fatalf("%d days, want 7", len(wk.Days))
	}
	if d := time.Unix(wk.Days[6].At, 0).In(ams); d.Day() != 17 || d.Hour() != 0 {
		t.Fatalf("the last day starts %v, want midnight on the 17th", d)
	}
	if wk.Days[6].Live != 2 || wk.Days[5].Live != 1 || wk.Days[4].Failed != 1 || wk.Days[0].Live != 1 {
		t.Fatalf("days %+v: want today 2, the 16th 1, a failure on the 15th, 1 on the 11th", wk.Days)
	}
	if wk.This.Live != 4 || wk.This.Failed != 1 || wk.This.Typical != 60 {
		t.Fatalf("this week %+v, want 4 live, 1 failed, typical 60 s", wk.This)
	}
	if wk.Prev.Live != 2 || wk.Prev.Failed != 0 || wk.Prev.Typical != 120 {
		t.Fatalf("week before %+v, want 2 live, typical 120 s", wk.Prev)
	}
	parts := wk.This.Runner + wk.This.Build + wk.This.Line + wk.This.Deploy
	if math.Abs(parts-wk.This.Typical) > 0.01 || math.Abs(wk.This.Build-40) > 0.01 {
		t.Fatalf("split %+v: the parts should add up to the typical push, build 40 s", wk.This)
	}

	// The handler reads the record and honours the zone the page sends.
	writeMetrics(t, `{"service":"a","run":1,"at":`+itoa(time.Now().Unix()-60)+`,"outcome":"live","total_sec":30,"build_sec":20,"deploy_sec":5}`,
		`{"service":"a","run":1,"at":`+itoa(time.Now().Unix()-60)+`,"outcome":"live","total_sec":30}`)
	w := httptest.NewRecorder()
	HandleWeek(w, httptest.NewRequest("GET", "/api/week?tz=Europe/Amsterdam", nil))
	var got Week
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.This.Live != 1 || got.Days[6].Live != 1 {
		t.Fatalf("handler: %d %s (a push recorded twice counts once)", w.Code, strings.TrimSpace(w.Body.String()))
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
