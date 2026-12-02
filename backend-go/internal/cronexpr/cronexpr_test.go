package cronexpr

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNext(t *testing.T) {
	base := time.Date(2026, 11, 4, 10, 17, 42, 0, time.UTC) // a Wednesday
	for _, test := range []struct{ expression, want string }{
		{"* * * * *", "2026-11-04T10:18:00Z"},
		{"*/15 * * * *", "2026-11-04T10:30:00Z"},
		{"0 3 * * *", "2026-11-05T03:00:00Z"},
		{"@daily", "2026-11-05T00:00:00Z"},
		{"@hourly", "2026-11-04T11:00:00Z"},
		{"30 9 * * 1-5", "2026-11-05T09:30:00Z"},
		{"0 0 * * 0", "2026-11-08T00:00:00Z"},
		{"0 0 * * 7", "2026-11-08T00:00:00Z"},
		{"0 0 1 * *", "2026-12-01T00:00:00Z"},
		{"0 0 29 2 *", "2028-02-29T00:00:00Z"},
		{"5,10 10 * * *", "2026-11-05T10:05:00Z"},
		{"20-40/10 10 * * *", "2026-11-04T10:20:00Z"},
		{"10/20 * * * *", "2026-11-04T10:30:00Z"},
		// Both days restricted: either one matches (the 6th, or the next Monday the 9th).
		{"0 0 6 * 1", "2026-11-06T00:00:00Z"},
		{"0 0 13 * 1", "2026-11-09T00:00:00Z"},
		{"@yearly", "2027-01-01T00:00:00Z"},
	} {
		schedule, err := Parse(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.expression, err)
		}
		if got := schedule.Next(base).Format(time.RFC3339); got != test.want {
			t.Errorf("%s: next = %s, want %s", test.expression, got, test.want)
		}
	}
}

func TestNextKeepsTheLocation(t *testing.T) {
	location := time.FixedZone("plus2", 2*3600)
	schedule, _ := Parse("0 3 * * *")
	got := schedule.Next(time.Date(2026, 11, 4, 3, 0, 0, 0, location))
	if want := time.Date(2026, 11, 5, 3, 0, 0, 0, location); !got.Equal(want) || got.Location() != location {
		t.Fatalf("next = %v, want %v", got, want)
	}
}

func TestNeverMatchingGivesZero(t *testing.T) {
	schedule, err := Parse("0 0 30 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if got := schedule.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !got.IsZero() {
		t.Fatalf("next = %v", got)
	}
}

func TestParseRefusals(t *testing.T) {
	for expression, want := range map[string]string{
		"":              "want 5 fields",
		"* * * *":       "want 5 fields",
		"60 * * * *":    "minute: 60 is outside 0-59",
		"* 24 * * *":    "hour: 24 is outside 0-23",
		"* * 0 * *":     "day of month: 0 is outside 1-31",
		"* * * 13 *":    "month: 13 is outside 1-12",
		"* * * * 8":     "day of week: 8 is outside 0-7",
		"*/0 * * * *":   "step \"0\" must be a positive number",
		"5-1 * * * *":   "runs backwards",
		"1,,2 * * * *":  "empty list item",
		"* * * JAN *":   "\"JAN\" is not a number",
		"@every 5m":     "unknown macro",
		"a-b * * * * *": "want 5 fields",
	} {
		if _, err := Parse(expression); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want %q", expression, err, want)
		}
	}
}

// nextWithin runs Next and fails the test when it does not return in time, since a schedule
// that cannot make progress would hang the trigger manager.
func nextWithin(t *testing.T, schedule *Schedule, after time.Time) time.Time {
	t.Helper()
	done := make(chan time.Time, 1)
	go func() { done <- schedule.Next(after) }()
	select {
	case got := <-done:
		return got
	case <-time.After(5 * time.Second):
		t.Fatalf("Next(%v) did not return", after)
		return time.Time{}
	}
}

func loadZone(t *testing.T, name string) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("zone %s unavailable: %v", name, err)
	}
	return location
}

func TestNextAcrossTimeZoneTransitions(t *testing.T) {
	newYork := loadZone(t, "America/New_York")
	for _, test := range []struct {
		name, expression string
		after            time.Time
		want             string
	}{
		// 02:00 does not exist on 2026-03-08; the search must move on to 03:00 EDT.
		{"spring forward reaches 03:00", "0 3 * * *", time.Date(2026, 3, 8, 0, 59, 0, 0, newYork), "2026-03-08T03:00:00-04:00"},
		{"spring forward from 01:30", "0 3 * * *", time.Date(2026, 3, 8, 1, 30, 0, 0, newYork), "2026-03-08T03:00:00-04:00"},
		// A wall time inside the gap does not exist, so that day is skipped.
		{"spring forward skips the gap time", "30 2 * * *", time.Date(2026, 3, 8, 0, 0, 0, 0, newYork), "2026-03-09T02:30:00-04:00"},
		// 01:30 happens twice on 2026-11-01; it fires once, at the first occurrence.
		{"fall back fires once", "30 1 * * *", time.Date(2026, 11, 1, 0, 0, 0, 0, newYork), "2026-11-01T01:30:00-04:00"},
		{"fall back does not fire again", "30 1 * * *", time.Date(2026, 11, 1, 1, 30, 0, 0, newYork), "2026-11-02T01:30:00-05:00"},
		{"fall back second pass is skipped", "30 1 * * *", time.Date(2026, 11, 1, 1, 10, 0, 0, newYork).Add(time.Hour), "2026-11-02T01:30:00-05:00"},
		{"hour after fall back", "0 2 * * *", time.Date(2026, 11, 1, 0, 0, 0, 0, newYork), "2026-11-01T02:00:00-05:00"},
		// The day branch makes progress over the gap day too.
		{"day branch across spring forward", "0 0 9 3 *", time.Date(2026, 3, 8, 0, 0, 0, 0, newYork), "2026-03-09T00:00:00-04:00"},
	} {
		schedule, err := Parse(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		got := nextWithin(t, schedule, test.after)
		if got.Format(time.RFC3339) != test.want {
			t.Errorf("%s: %s after %v = %s, want %s", test.name, test.expression, test.after, got.Format(time.RFC3339), test.want)
		}
	}
}

func TestNextEveryMinuteAcrossSpringForward(t *testing.T) {
	newYork := loadZone(t, "America/New_York")
	schedule, err := Parse("* * * * *")
	if err != nil {
		t.Fatal(err)
	}
	// Spring forward: 01:59 EST is followed by 03:00 EDT, one minute later.
	got := nextWithin(t, schedule, time.Date(2026, 3, 8, 1, 59, 0, 0, newYork).Add(-time.Second))
	if want := "2026-03-08T01:59:00-05:00"; got.Format(time.RFC3339) != want {
		t.Fatalf("next = %s, want %s", got.Format(time.RFC3339), want)
	}
	got = nextWithin(t, schedule, got)
	if want := "2026-03-08T03:00:00-04:00"; got.Format(time.RFC3339) != want {
		t.Fatalf("next = %s, want %s", got.Format(time.RFC3339), want)
	}
}

// A schedule whose hour is * matches by absolute time, so the repeated hour of a fall-back
// does not silence it, while a restricted hour fires once (TestNextAcrossTimeZoneTransitions).
func TestNextEveryHourFiresThroughFallBack(t *testing.T) {
	newYork := loadZone(t, "America/New_York")
	for _, test := range []struct {
		expression string
		after      time.Time
		want       []string
	}{
		{"0 * * * *", time.Date(2026, 11, 1, 0, 30, 0, 0, newYork),
			[]string{"2026-11-01T01:00:00-04:00", "2026-11-01T01:00:00-05:00", "2026-11-01T02:00:00-05:00"}},
		{"*/30 * * * *", time.Date(2026, 11, 1, 0, 45, 0, 0, newYork),
			[]string{"2026-11-01T01:00:00-04:00", "2026-11-01T01:30:00-04:00", "2026-11-01T01:00:00-05:00", "2026-11-01T01:30:00-05:00"}},
		{"@hourly", time.Date(2026, 11, 1, 0, 30, 0, 0, newYork),
			[]string{"2026-11-01T01:00:00-04:00", "2026-11-01T01:00:00-05:00", "2026-11-01T02:00:00-05:00"}},
	} {
		schedule, err := Parse(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.expression, err)
		}
		got := test.after
		for _, want := range test.want {
			got = nextWithin(t, schedule, got)
			if got.Format(time.RFC3339) != want {
				t.Fatalf("%s: next = %s, want %s", test.expression, got.Format(time.RFC3339), want)
			}
		}
	}
}

// In a zone east of UTC, time.Date can resolve a wall time of the repeated hour to its second
// pass. A restricted hour must still fire at the first pass (Berlin 2026-10-25: 03:00 CEST
// goes back to 02:00 CET).
func TestNextIntoRepeatedHourFiresAtFirstPass(t *testing.T) {
	berlin := loadZone(t, "Europe/Berlin")
	for _, test := range []struct {
		name, expression string
		after            time.Time
		want             []string
	}{
		{"jump from the hour before", "30 2 * * *", time.Date(2026, 10, 25, 1, 45, 0, 0, berlin),
			[]string{"2026-10-25T02:30:00+02:00", "2026-10-26T02:30:00+01:00"}},
		{"jump from the day before", "0 2 * * *", time.Date(2026, 10, 25, 0, 0, 0, 0, berlin),
			[]string{"2026-10-25T02:00:00+02:00", "2026-10-26T02:00:00+01:00"}},
		{"every hour keeps both passes", "0 * * * *", time.Date(2026, 10, 25, 1, 30, 0, 0, berlin),
			[]string{"2026-10-25T02:00:00+02:00", "2026-10-25T02:00:00+01:00", "2026-10-25T03:00:00+01:00"}},
	} {
		schedule, err := Parse(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		got := test.after
		for _, want := range test.want {
			got = nextWithin(t, schedule, got)
			if got.Format(time.RFC3339) != want {
				t.Fatalf("%s: %s: next = %s, want %s", test.name, test.expression, got.Format(time.RFC3339), want)
			}
		}
	}
}

func TestNextWithHalfHourOffsets(t *testing.T) {
	kolkata := loadZone(t, "Asia/Kolkata")
	schedule, err := Parse("0 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	got := nextWithin(t, schedule, time.Date(2026, 6, 1, 10, 20, 0, 0, kolkata))
	if want := "2026-06-01T11:00:00+05:30"; got.Format(time.RFC3339) != want {
		t.Fatalf("next = %s, want %s", got.Format(time.RFC3339), want)
	}
	lordHowe := loadZone(t, "Australia/Lord_Howe") // a 30-minute DST shift
	half, err := Parse("45 1 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-04-05 02:00 LHDT falls back to 01:30 LHST; 01:45 is wall time seen twice.
	got = nextWithin(t, half, time.Date(2026, 4, 5, 0, 0, 0, 0, lordHowe))
	if want := "2026-04-05T01:45:00+11:00"; got.Format(time.RFC3339) != want {
		t.Fatalf("next = %s, want %s", got.Format(time.RFC3339), want)
	}
	got = nextWithin(t, half, got)
	if want := "2026-04-06T01:45:00+10:30"; got.Format(time.RFC3339) != want {
		t.Fatalf("next = %s, want %s", got.Format(time.RFC3339), want)
	}
}

// Pacific/Chatham goes forward at 02:45 +12:45 to 03:45 +13:45 on 2026-09-27 local time
// (2026-09-26 14:00 UTC), so
// the skipped wall time ends in the middle of hour 3. The minutes of hour 3 that exist
// (03:45 to 03:59) must not be skipped, while a wall time inside the gap is.
func TestNextAfterAGapThatEndsInsideAnHour(t *testing.T) {
	chatham := loadZone(t, "Pacific/Chatham")
	after := time.Date(2026, 9, 26, 13, 15, 0, 0, time.UTC).In(chatham) // 02:00 +12:45
	for _, test := range []struct {
		expression, want string
		offset           int
	}{
		{"50 3 * * *", "2026-09-27T03:50:00+13:45", 13*3600 + 45*60},
		{"45 3 * * *", "2026-09-27T03:45:00+13:45", 13*3600 + 45*60},
		// 03:30 is in the gap; the next one is the following day.
		{"30 3 * * *", "2026-09-28T03:30:00+13:45", 13*3600 + 45*60},
	} {
		schedule, err := Parse(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.expression, err)
		}
		want, err := time.Parse(time.RFC3339, test.want)
		if err != nil {
			t.Fatal(err)
		}
		got := nextWithin(t, schedule, after)
		if !got.Equal(want) {
			t.Errorf("%s after %v = %s, want %s", test.expression, after, got.Format(time.RFC3339), test.want)
		}
		if _, offset := got.Zone(); offset != test.offset {
			t.Errorf("%s: offset = %d, want %d", test.expression, offset, test.offset)
		}
	}
}

// America/St_Johns went forward at 00:01 -03:30 to 01:01 -02:30 (2010-03-14 03:31 UTC). From
// 03:30 UTC the wall-clock hour 1 normalizes to that same instant, so Next takes the
// fallback step of forward; it must still stop at 03:31 UTC, where hour 1 begins to exist.
func TestNextAfterAGapThatEndsInsideAnHourFromTheFallback(t *testing.T) {
	stJohns := loadZone(t, "America/St_Johns")
	after := time.Date(2010, 3, 14, 3, 29, 0, 0, time.UTC).In(stJohns)
	for _, test := range []struct {
		expression, want string
	}{
		{"30 1 * * *", "2010-03-14T01:30:00-02:30"},
		{"1 1 * * *", "2010-03-14T01:01:00-02:30"},
		// 01:00 is in the gap; the next one is the following day.
		{"0 1 * * *", "2010-03-15T01:00:00-02:30"},
	} {
		schedule, err := Parse(test.expression)
		if err != nil {
			t.Fatalf("%s: %v", test.expression, err)
		}
		want, err := time.Parse(time.RFC3339, test.want)
		if err != nil {
			t.Fatal(err)
		}
		got := nextWithin(t, schedule, after)
		if !got.Equal(want) {
			t.Errorf("%s after %v = %s, want %s", test.expression, after, got.Format(time.RFC3339), test.want)
		}
		if _, offset := got.Zone(); offset != -9000 {
			t.Errorf("%s: offset = %d, want -9000", test.expression, offset)
		}
	}
}

func TestParseFieldStepDoesNotOverflow(t *testing.T) {
	minute := field{"minute", 0, 59}
	huge := strconv.Itoa(math.MaxInt)
	for _, text := range []string{"2/" + huge, "2-50/" + huge} {
		got, err := parseField(text, minute)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if want := uint64(1) << 2; got != want {
			t.Errorf("%s: set = %b, want only minute 2", text, got)
		}
	}
	got, err := parseField("1/20", minute)
	if err != nil {
		t.Fatal(err)
	}
	if want := uint64(1<<1 | 1<<21 | 1<<41); got != want {
		t.Errorf("1/20: set = %b, want %b", got, want)
	}
}
