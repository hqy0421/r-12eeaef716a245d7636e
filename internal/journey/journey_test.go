package journey

import (
	"slices"
	"testing"
	"time"

	"fareweave/internal/events"
)

var (
	northBoardAt  = time.Date(2026, 2, 1, 3, 32, 0, 0, time.FixedZone("UTC+08", 8*60*60))
	southAlightAt = northBoardAt.Add(23 * time.Minute)
)

func booking(tapID, reader, code, kind string, paid int64, at time.Time) events.Assignment {
	return events.Assignment{
		Tap: events.Tap{
			ID: tapID, Card: "demo-42", RunID: "A-0131", Vehicle: "N27",
			Reader: reader, Code: code, Kind: events.Kind(kind), Paid: paid, At: at,
		},
		Stop:       map[string]string{"dock-n": "north", "dock-x": "junction"}[code],
		Position:   map[string]int{"dock-n": 0, "dock-x": 2}[code],
		ServiceDay: "2026-01-31",
		Carrier:    "alder",
	}
}

func TestMirrorCollapsesOneCredentialPresentation(t *testing.T) {
	rows := []events.Assignment{
		booking("front", "N27-front", "dock-n", "board", 500, northBoardAt),
		booking("rear", "N27-rear", "dock-n", "board", 500, northBoardAt),
		booking("rear-out", "N27-rear", "dock-x", "alight", 0, southAlightAt),
		booking("front-out", "N27-front", "dock-x", "alight", 0, southAlightAt),
	}
	got := Build(rows)
	if len(got.Journeys) != 1 || len(got.Journeys[0].Legs) != 1 {
		t.Fatalf("mirrors must collapse to one journey and leg: %+v", got.Journeys)
	}
	if got.Journeys[0].Legs[0].Weight != 2 {
		t.Fatalf("weight = %d, want 2", got.Journeys[0].Legs[0].Weight)
	}
	if len(got.Issues) != 0 || len(got.Suspended) != 0 {
		t.Fatalf("consistent mirrors raise nothing: %+v", got)
	}
}

func TestMirrorNeverAbsorbsLaterPayment(t *testing.T) {
	rows := []events.Assignment{
		booking("front", "N27-front", "dock-n", "board", 500, northBoardAt),
		booking("rear", "N27-rear", "dock-n", "board", 500, northBoardAt),
		booking("rear-out", "N27-rear", "dock-x", "alight", 0, southAlightAt),
		// A second paid presentation outside the mirror window is a new fare.
		booking("again", "N27-front", "dock-n", "board", 500, southAlightAt.Add(2*time.Minute)),
	}
	got := Build(rows)
	if len(got.Journeys) != 2 {
		t.Fatalf("a later payment must open its own journey: %+v", got.Journeys)
	}
}

func TestMirrorConflictSuspendsAndKeepsBothReports(t *testing.T) {
	rows := []events.Assignment{
		booking("rear", "N27-rear", "dock-n", "board", 500, northBoardAt),
		booking("front", "N27-front", "dock-n", "board", 500, northBoardAt.Add(30*time.Second)),
	}
	got := Build(rows)
	if len(got.Journeys) != 1 || !got.Journeys[0].Suspended {
		t.Fatalf("conflicting pair must be held, not paid: %+v", got.Journeys)
	}
	if got.Journeys[0].Legs[0].Suspended != true {
		t.Fatalf("contested leg must be flagged")
	}
	if !slices.Equal(got.Suspended, []string{"front", "rear"}) {
		t.Fatalf("suspended = %v, want both reports", got.Suspended)
	}
	for _, issue := range got.Issues {
		if issue.Code == "mirror_time_conflict" {
			return
		}
	}
	t.Fatalf("missing conflict issue: %+v", got.Issues)
}

func TestMirrorResultIgnoresReportOrder(t *testing.T) {
	base := []events.Assignment{
		booking("front", "N27-front", "dock-n", "board", 500, northBoardAt),
		booking("rear", "N27-rear", "dock-n", "board", 500, northBoardAt),
		booking("rear-out", "N27-rear", "dock-x", "alight", 0, southAlightAt),
		booking("front-out", "N27-front", "dock-x", "alight", 0, southAlightAt),
	}
	forward := Build(base)
	reversed := slices.Clone(base)
	slices.Reverse(reversed)
	got := Build(reversed)
	if len(got.Journeys) != len(forward.Journeys) {
		t.Fatalf("journeys differ by order")
	}
	for i := range forward.Journeys {
		j, k := forward.Journeys[i], got.Journeys[i]
		if j.ID != k.ID || j.Paid != k.Paid || len(j.Legs) != len(k.Legs) {
			t.Fatalf("journey %d differs by order: %+v vs %+v", i, j, k)
		}
		if j.Legs[0].Alight != nil && j.Legs[0].Alight.Tap.ID != k.Legs[0].Alight.Tap.ID {
			t.Fatalf("alight identity depends on order: %q vs %q",
				j.Legs[0].Alight.Tap.ID, k.Legs[0].Alight.Tap.ID)
		}
	}
	if !slices.Equal(got.Suspended, forward.Suspended) {
		t.Fatalf("suspended evidence depends on order")
	}
}
