package httpapi_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"fareweave/internal/clearing"
	"fareweave/internal/events"
	"fareweave/internal/httpapi"
	"fareweave/internal/journey"
	"fareweave/internal/ledger"
)

func tapBody(id, reader, code, at, kind string, paid int64) json.RawMessage {
	tap := events.Tap{
		ID: id, Card: "demo-42", RunID: "A-0131", Vehicle: "N27",
		Reader: reader, Code: code, Kind: events.Kind(kind), Paid: paid,
	}
	raw, err := json.Marshal(tap)
	if err != nil {
		panic(err)
	}
	// Marshal stamps a zero time; put the requested RFC 3339 instant back.
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic(err)
	}
	fields["at"] = at
	out, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return out
}

// mirrorLedger publishes the month-end runs and returns a handler over a
// fresh file plus the four catalog steps that precede the taps.
func mirrorLedger(t *testing.T) (*ledger.Store, string, http.Handler) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "state.json")
	s := open(t, file)
	h := httpapi.New(s, fixedNow)
	for _, catalogStep := range example(t)[:4] {
		request(t, h, catalogStep, http.StatusNoContent)
	}
	return s, file, h
}

func TestFrontRearMirrorMergesOneCredential(t *testing.T) {
	_, _, h := mirrorLedger(t)
	// One credible presentation: the card pays once at north.
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-rear", "N27-rear", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusCreated)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-front", "N27-front", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusCreated)

	// The alight mirror is also one presentation, not a second alight.
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"alight-front", "N27-front", "dock-x", "2026-02-01T03:55:00+08:00", "alight", 0)}, http.StatusCreated)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"alight-rear", "N27-rear", "dock-x", "2026-02-01T03:55:00+08:00", "alight", 0)}, http.StatusCreated)
	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/demo-42"}, http.StatusOK))
	check(t, "one journey", len(built.Journeys), 1)
	check(t, "one leg per presentation", len(built.Journeys[0].Legs), 1)
	check(t, "no issues", built.Issues, []journey.Issue{})
	check(t, "no suspended evidence", built.Suspended, []string{})
	if got, want := built.Journeys[0].Paid, int64(500); got != want {
		t.Fatalf("paid = %d, want %d", got, want)
	}
	check(t, "merged alight weight", built.Journeys[0].Legs[0].Weight, 2)
	// Both original reports stay readable through the usual tap desk.
	request(t, h, step{Method: "GET", Path: "/taps/board-front"}, http.StatusOK)
	request(t, h, step{Method: "GET", Path: "/taps/alight-front"}, http.StatusOK)

	jan := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "one posting", len(jan.Postings), 1)
	check(t, "single fare", jan.Totals, clearing.Allocation{"alder": 500})
}

func TestLaterRealSecondPaymentIsNotMerged(t *testing.T) {
	_, _, h := mirrorLedger(t)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"first-front", "N27-front", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusCreated)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"first-rear", "N27-rear", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusCreated)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"first-alight", "N27-rear", "dock-x", "2026-02-01T03:55:00+08:00", "alight", 0)}, http.StatusCreated)
	// Same vehicle, same card, a genuine second fare after the first alight.
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"second-front", "N27-front", "dock-n", "2026-02-01T03:58:00+08:00", "board", 500)}, http.StatusCreated)

	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/demo-42"}, http.StatusOK))
	check(t, "two journeys", len(built.Journeys), 2)
	if built.Journeys[0].Paid != 500 || built.Journeys[1].Paid != 500 {
		t.Fatalf("both payments must stand: %+v", built.Journeys)
	}
	jan := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "both payments post", jan.Totals, clearing.Allocation{"alder": 1000})
}

func TestMirrorContradictionSuspendsWithheldEvidence(t *testing.T) {
	s, _, h := mirrorLedger(t)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-rear", "N27-rear", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusCreated)
	// A rear report of one presentation disagrees on time; it is withheld,
	// not silently dropped, and nothing posts.
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-front", "N27-front", "dock-n", "2026-02-01T03:32:30+08:00", "board", 500)}, http.StatusCreated)

	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/demo-42"}, http.StatusOK))
	check(t, "one withheld presentation", len(built.Journeys), 1)
	check(t, "contested journey flagged", built.Journeys[0].Suspended, true)
	check(t, "contested leg flagged", built.Journeys[0].Legs[0].Suspended, true)
	check(t, "both reports listed", built.Suspended, []string{"board-front", "board-rear"})
	if !slices.Contains(built.Issues, journey.Issue{TapID: "board-front", Code: "mirror_time_conflict"}) ||
		!slices.Contains(built.Issues, journey.Issue{TapID: "board-rear", Code: "mirror_time_conflict"}) {
		t.Fatalf("both reports must carry the conflict: %+v", built.Issues)
	}
	jan := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "withheld fare", jan.Totals, clearing.Allocation{})
	check(t, "pending posting", jan.Postings[0].Suspended, true)
	check(t, "pending amount", jan.Postings[0].Delta, clearing.Allocation{})
	check(t, "suspended evidence reported", jan.Suspended, []string{"board-front", "board-rear"})

	// Replaying either report is idempotent; the original evidence stays
	// stored even while the pair is withheld.
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-rear", "N27-rear", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusOK)
	state, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"board-front", "board-rear"} {
		if _, found := state.Taps[id]; !found {
			t.Fatalf("raw mirror report %q must remain stored", id)
		}
	}
}

func TestMirrorAmountConflictHaltsPayment(t *testing.T) {
	_, _, h := mirrorLedger(t)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-front", "N27-front", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusCreated)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-rear", "N27-rear", "dock-n", "2026-02-01T03:32:00+08:00", "board", 300)}, http.StatusCreated)

	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/demo-42"}, http.StatusOK))
	check(t, "contradiction flagged", built.Suspended, []string{"board-front", "board-rear"})
	if len(built.Journeys) != 1 || !built.Journeys[0].Suspended {
		t.Fatalf("contested journey withholds its fare: %+v", built.Journeys)
	}
	jan := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "no payment until reconciled", jan.Totals, clearing.Allocation{})
}

func journeyAndTotals(t *testing.T, h http.Handler) (journey.Result, clearing.Report) {
	t.Helper()
	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/demo-42"}, http.StatusOK))
	report := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	return built, report
}

func TestMirrorReplayOrderAndRestartAgree(t *testing.T) {
	reports := []json.RawMessage{
		tapBody("board-rear", "N27-rear", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500),
		tapBody("board-front", "N27-front", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500),
		tapBody("alight-rear", "N27-rear", "dock-x", "2026-02-01T03:55:00+08:00", "alight", 0),
		tapBody("alight-front", "N27-front", "dock-x", "2026-02-01T03:55:00+08:00", "alight", 0),
	}
	run := func(order []json.RawMessage, restart bool) (journey.Result, clearing.Report) {
		_, file, h := mirrorLedger(t)
		for _, body := range order {
			request(t, h, step{Method: "POST", Path: "/taps", Body: body}, http.StatusCreated)
		}
		if restart {
			h = httpapi.New(open(t, file), fixedNow)
		}
		return journeyAndTotals(t, h)
	}

	baseJourney, baseReport := run(reports, false)
	reversedJourney, reversedReport := run([]json.RawMessage{reports[3], reports[2], reports[1], reports[0]}, false)
	restartedJourney, restartedReport := run(reports, true)

	check(t, "reversed journeys", reversedJourney, baseJourney)
	check(t, "restarted journeys", restartedJourney, baseJourney)
	check(t, "reversed postings", reversedReport.Postings, baseReport.Postings)
	check(t, "reversed totals", reversedReport.Totals, baseReport.Totals)
	check(t, "restarted postings", restartedReport.Postings, baseReport.Postings)
	check(t, "restarted totals", restartedReport.Totals, baseReport.Totals)
	if !reflect.DeepEqual(baseJourney.Journeys[0].Legs[0].Alight.Tap.ID,
		"alight-front") {
		t.Fatalf("canonical alight identity = %q", baseJourney.Journeys[0].Legs[0].Alight.Tap.ID)
	}
}

func TestPostedFareHoldsWhenMirrorLaterContradicts(t *testing.T) {
	_, _, h := mirrorLedger(t)
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-front", "N27-front", "dock-n", "2026-02-01T03:32:00+08:00", "board", 500)}, http.StatusCreated)
	jan := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "January fare", jan.Totals, clearing.Allocation{"alder": 500})
	request(t, h, step{Method: "POST", Path: "/cycles/2026-01/close"}, http.StatusOK)

	// A late rear report disagrees with the boarding already posted.
	request(t, h, step{Method: "POST", Path: "/taps", Body: tapBody(
		"board-rear", "N27-rear", "dock-n", "2026-02-01T03:32:30+08:00", "board", 500)}, http.StatusCreated)
	feb := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-02/preview"}, http.StatusOK))
	check(t, "posted fare held", feb.Totals, clearing.Allocation{})
	check(t, "held posting flagged", feb.Postings[0].Suspended, true)
	check(t, "held posting keeps target", feb.Postings[0].Target, clearing.Allocation{"alder": 500})
	check(t, "both reports held", feb.Suspended, []string{"board-front", "board-rear"})
}
