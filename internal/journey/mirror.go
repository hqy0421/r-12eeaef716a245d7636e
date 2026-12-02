// Package journey pairs taps and groups successive paid and transfer legs.
package journey

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"fareweave/internal/events"
)

// MirrorWindow is the longest skew tolerated between the front and rear
// reader reports of one physical presentation of a card. Reports of one
// presentation farther apart than this are treated as separate events (a
// genuinely later boarding), while any skew inside the window is a
// contradiction that suspends the pair.
const MirrorWindow = time.Minute

// logicalEvent is one physical presentation of one credential. Reports from
// the front and rear readers of the same vehicle collapse into a single
// event; the primary report is chosen by canonical tap identity so that the
// result does not depend on the order reports arrived in.
type logicalEvent struct {
	Primary  events.Assignment
	Members  []events.Assignment
	Issue    string // assignment issue carried by a lone report
	Conflict string // "", mirror_time_conflict or mirror_amount_conflict
}

// mirrorIDs returns the reports that mirror the primary, not the primary itself.
func (e logicalEvent) mirrorIDs() []string {
	ids := make([]string, 0, len(e.Members)-1)
	for _, member := range e.Members {
		if member.Tap.ID != e.Primary.Tap.ID {
			ids = append(ids, member.Tap.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func canonicalKey(t events.Tap) string {
	// Every field that can distinguish one report from another is included,
	// with the raw ID breaking the remaining ties.
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d|%s|%s",
		t.At.UTC().Format(time.RFC3339Nano), t.Kind, t.Card, t.Vehicle,
		t.RunID, t.Code, t.Paid, t.Reader, t.ID)
}

func compareAssignments(a, b events.Assignment) int {
	if cmp := a.Tap.At.Compare(b.Tap.At); cmp != 0 {
		return cmp
	}
	// Simultaneous records sort alights before boards, then by canonical
	// identity, exactly as settlement orders them.
	if a.Tap.Kind != b.Tap.Kind {
		if a.Tap.Kind == events.Alight {
			return -1
		}
		return 1
	}
	return strings.Compare(canonicalKey(a.Tap), canonicalKey(b.Tap))
}

// mirrorEvents collapses front/rear reports of the same credential on the
// same vehicle, run, reader code and kind into one physical event. Only
// reports of one credential merge: a differing card is a different
// credential and never absorbs another card's paid boarding. A later
// presentation outside MirrorWindow stays a separate event, so a real second
// payment on the same vehicle is never absorbed.
func mirrorEvents(rows []events.Assignment) []logicalEvent {
	groups := make(map[string][]events.Assignment)
	for _, row := range rows {
		if row.Issue != "" {
			continue
		}
		key := fmt.Sprintf("%s|%s|%s|%s|%s", row.Tap.Card, row.Tap.Vehicle,
			row.Tap.RunID, row.Tap.Code, row.Tap.Kind)
		groups[key] = append(groups[key], row)
	}

	logical := make([]logicalEvent, 0, len(rows))
	for _, row := range rows {
		if row.Issue != "" {
			logical = append(logical, logicalEvent{
				Primary: row, Members: []events.Assignment{row}, Issue: row.Issue,
			})
		}
	}
	for _, group := range groups {
		slices.SortFunc(group, compareAssignments)
		used := make([]bool, len(group))
		for i, row := range group {
			if used[i] {
				continue
			}
			partner := -1
			for j := i + 1; j < len(group); j++ {
				if used[j] || group[j].Tap.Reader == row.Tap.Reader {
					continue
				}
				if group[j].Tap.At.Sub(row.Tap.At) > MirrorWindow {
					// Later reports only drift further; no partner can follow.
					break
				}
				partner = j
				break
			}
			if partner < 0 {
				logical = append(logical, logicalEvent{Primary: row, Members: []events.Assignment{row}})
				continue
			}
			used[i], used[partner] = true, true
			members := []events.Assignment{row, group[partner]}
			slices.SortFunc(members, compareAssignments)
			event := logicalEvent{Primary: members[0], Members: members}
			switch {
			case members[0].Tap.Paid != members[1].Tap.Paid:
				event.Conflict = "mirror_amount_conflict"
				// The report that carries a payment is the one worth
				// inspecting; the other report still suspends it.
				if members[1].Tap.Paid > members[0].Tap.Paid {
					event.Primary = members[1]
				}
			case !members[0].Tap.At.Equal(members[1].Tap.At):
				event.Conflict = "mirror_time_conflict"
			}
			logical = append(logical, event)
		}
	}
	slices.SortFunc(logical, func(a, b logicalEvent) int {
		return compareAssignments(a.Primary, b.Primary)
	})
	return logical
}
