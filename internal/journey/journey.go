// Package journey pairs taps and groups successive paid and transfer legs.
package journey

import (
	"slices"
	"time"

	"fareweave/internal/events"
)

const TransferWindow = 90 * time.Minute

type Leg struct {
	Board  events.Assignment  `json:"board"`
	Alight *events.Assignment `json:"alight,omitempty"`
	Weight int                `json:"weight"`
	// Suspended marks a leg whose evidence contradicts itself, such as the
	// front and rear reports of its boarding. It is kept for inspection but
	// contributes nothing to settlement.
	Suspended bool `json:"suspended,omitempty"`
}

type Journey struct {
	ID         string    `json:"id"`
	Card       string    `json:"card"`
	FirstAt    time.Time `json:"first_at"`
	ServiceDay string    `json:"service_day"`
	Paid       int64     `json:"paid_cents"`
	// Suspended marks a journey with contested evidence. Its fare is withheld.
	Suspended bool  `json:"suspended,omitempty"`
	Legs      []Leg `json:"legs"`
}

type Issue struct {
	TapID string `json:"tap_id"`
	Code  string `json:"code"`
}

type Result struct {
	Journeys []Journey `json:"journeys"`
	Issues   []Issue   `json:"issues"`
	// Suspended lists every tap ID that settlement must withhold while its
	// evidence is being reconciled.
	Suspended []string `json:"suspended"`
}

type cursor struct {
	index int
}

func Build(rows []events.Assignment) Result {
	result := Result{Journeys: []Journey{}, Issues: []Issue{}, Suspended: []string{}}
	cards := make(map[string]cursor)
	for _, event := range mirrorEvents(rows) {
		if event.Issue != "" {
			result.addIssue(event.Primary.Tap.ID, event.Issue)
			continue
		}
		held := event.Conflict != ""
		result.place(event.Primary, cards, held)
		if held {
			result.recordConflict(event)
		}
	}
	for i := range result.Journeys {
		j := &result.Journeys[i]
		for k := range j.Legs {
			if j.Legs[k].Alight == nil {
				result.addIssue(j.Legs[k].Board.Tap.ID, "missing_alight")
			}
			if j.Legs[k].Suspended {
				result.markSuspended(j.Legs[k].Board.Tap.ID)
			}
		}
		if j.Suspended {
			result.markSuspended(j.ID)
		}
	}
	slices.Sort(result.Suspended)
	return result
}

// place applies the ordinary pairing rules to one physical presentation.
// A held presentation is recorded where it would have counted, flagged as
// suspended, so the operator can review the affected leg rather than see it
// silently disappear.
func (r *Result) place(row events.Assignment, cards map[string]cursor, held bool) {
	current, known := cards[row.Tap.Card]
	if row.Tap.Kind == events.Alight {
		if !known {
			r.addIssue(row.Tap.ID, "missing_board")
			return
		}
		j := &r.Journeys[current.index]
		leg := &j.Legs[len(j.Legs)-1]
		switch {
		case leg.Alight != nil || leg.Board.Tap.RunID != row.Tap.RunID:
			r.addIssue(row.Tap.ID, "missing_board")
		case !row.Tap.At.After(leg.Board.Tap.At) || row.Position <= leg.Board.Position:
			r.addIssue(row.Tap.ID, "invalid_alight_order")
		default:
			leg.Alight = &row
			leg.Weight = row.Position - leg.Board.Position
			if held {
				leg.Suspended, j.Suspended = true, true
			}
		}
		return
	}

	if row.Tap.Paid > 0 {
		cards[row.Tap.Card] = cursor{index: len(r.Journeys)}
		r.Journeys = append(r.Journeys, Journey{
			ID: row.Tap.ID, Card: row.Tap.Card, FirstAt: row.Tap.At,
			ServiceDay: row.ServiceDay, Paid: row.Tap.Paid,
			Suspended: held,
			Legs:      []Leg{{Board: row, Weight: 1, Suspended: held}},
		})
		return
	}
	if known {
		j := &r.Journeys[current.index]
		previous := j.Legs[len(j.Legs)-1]
		if previous.Alight != nil && previous.Alight.Stop == row.Stop &&
			row.Tap.At.Sub(j.FirstAt) <= TransferWindow {
			j.Legs = append(j.Legs, Leg{Board: row, Weight: 1})
			if held {
				j.Legs[len(j.Legs)-1].Suspended = true
				j.Suspended = true
			}
			return
		}
	}
	r.addIssue(row.Tap.ID, "unqualified_transfer")
}

// recordConflict lists both reports of a contradictory pair as issues and as
// withheld evidence, so neither is dropped and the fare stays pending.
func (r *Result) recordConflict(event logicalEvent) {
	for _, id := range event.mirrorIDs() {
		r.addIssue(id, event.Conflict)
	}
	r.addIssue(event.Primary.Tap.ID, event.Conflict)
	for _, member := range event.Members {
		r.markSuspended(member.Tap.ID)
	}
}

func (r *Result) addIssue(tap, code string) {
	r.Issues = append(r.Issues, Issue{TapID: tap, Code: code})
}

func (r *Result) markSuspended(tapIDs ...string) {
	for _, id := range tapIDs {
		if !containsID(r.Suspended, id) {
			r.Suspended = append(r.Suspended, id)
		}
	}
}

func containsID(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}
