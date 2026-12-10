package engine

import (
	"encoding/json"
	"testing"
	"time"
)

// The last 7 days are the owner's days, the 7 before are counted apart, and the
// typical push is split into where its time went.
func TestWeekCountsTheOwnersDaysAndTheWeekBefore(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no zone data")
	}
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, zone)
	at := func(day, hour, minute int) int64 { return time.Date(2026, 11, day, hour, minute, 0, 0, zone).Unix() }
	live := func(t int64, total, q, b, d float64) PushMetric {
		return PushMetric{At: t, Outcome: "live", TotalSec: total, QueueSec: q, BuildSec: b, DeploySec: d}
	}
	pushes := []PushMetric{
		live(at(16, 23, 30), 60, 10, 40, 10), // late on the 16th in New York, already the 17th in some zones: the 16th
		live(at(17, 0, 30), 60, 10, 40, 10),  // just after midnight: today
		live(at(17, 9, 0), 60, 10, 40, 10),
		{At: at(15, 12, 0), Outcome: "build_failed"},
		live(at(11, 12, 0), 60, 10, 40, 10), // 6 days ago: the first of the 7
		live(at(10, 23, 0), 90, 30, 50, 10), // 7 days ago: the week before
		live(at(4, 12, 0), 120, 60, 50, 10),
		live(at(3, 23, 59), 999, 0, 0, 0), // 14 days ago: counted nowhere
	}
	wk := weekOf(pushes, now, zone)
	if len(wk.Days) != 7 {
		t.Fatalf("%d days, want 7", len(wk.Days))
	}
	if d := time.Unix(wk.Days[6].At, 0).In(zone); d.Day() != 17 || d.Hour() != 0 {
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

	// It reads the whole record, each push once.
	writeMetrics(t, `{"service":"a","run":1,"at":`+itoa(time.Now().Unix()-60)+`,"outcome":"live","total_sec":30,"build_sec":20,"deploy_sec":5}`,
		`{"service":"a","run":1,"at":`+itoa(time.Now().Unix()-60)+`,"outcome":"live","total_sec":30}`)
	zone, _ = time.LoadLocation("America/New_York")
	got, err := TheWeek(zone)
	if err != nil || got.This.Live != 1 || got.Days[6].Live != 1 {
		t.Fatalf("from the record: %+v %v (a push recorded twice counts once)", got, err)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
