package index_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/index"
)

func sum(id, created, active string, mod func(*session.Summary)) session.Summary {
	s := session.NewSummary()
	s.ID, s.CreatedAt, s.LastActivityAt = id, created, active
	s.Source, s.RequestedBy = session.SourceHuman, "ann"
	if mod != nil {
		mod(&s)
	}
	return s
}

func ids(sums []session.Summary) []string {
	out := make([]string, len(sums))
	for i, s := range sums {
		out[i] = s.ID
	}
	return out
}

func ts(minute int) string {
	return time.Date(2026, 1, 1, 12, minute, 0, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
}

func admitAll(session.Summary) (bool, error) { return true, nil }

func TestOrderIsMostRecentlyActiveFirstThenByID(t *testing.T) {
	sums := []session.Summary{
		sum("ses_b", ts(0), ts(5), nil),
		sum("ses_a", ts(1), ts(5), nil),
		sum("ses_c", ts(2), ts(9), nil),
		sum("ses_d", ts(3), ts(1), nil),
	}
	index.Order(sums)
	if got, want := ids(sums), []string{"ses_c", "ses_a", "ses_b", "ses_d"}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestFilterMatchesEveryFieldByEqualityOrMembership(t *testing.T) {
	obj := session.ObjectRef{APIGroup: "apps", Kind: "Deployment", Namespace: "prod", Name: "web"}
	s := sum("ses_a", ts(10), ts(20), func(s *session.Summary) {
		s.Source, s.Trigger, s.TriggerInstance, s.RequestedBy = session.SourceTrigger, "high-error-rate", "ins_1", "trigger:high-error-rate"
		s.Namespaces, s.Objects, s.Proposals = []string{"a", "b"}, []session.ObjectRef{obj}, []string{"p1"}
	})
	other := session.ObjectRef{Kind: "Pod", Namespace: "prod", Name: "web"}
	cases := []struct {
		name string
		f    index.Filter
		want bool
	}{
		{"empty", index.Filter{}, true},
		{"source", index.Filter{Source: session.SourceTrigger}, true},
		{"wrong source", index.Filter{Source: session.SourceHuman}, false},
		{"trigger", index.Filter{Trigger: "high-error-rate"}, true},
		{"wrong trigger", index.Filter{Trigger: "x"}, false},
		{"triggerInstance", index.Filter{TriggerInstance: "ins_1"}, true},
		{"wrong triggerInstance", index.Filter{TriggerInstance: "ins_2"}, false},
		{"requestedBy", index.Filter{RequestedBy: "trigger:high-error-rate"}, true},
		{"wrong requestedBy", index.Filter{RequestedBy: "ann"}, false},
		{"namespace member", index.Filter{Namespace: "b"}, true},
		{"namespace missing", index.Filter{Namespace: "c"}, false},
		{"object", index.Filter{Object: &obj}, true},
		{"object differs in one field", index.Filter{Object: &other}, false},
		{"proposal", index.Filter{Proposal: "p1"}, true},
		{"wrong proposal", index.Filter{Proposal: "p2"}, false},
		{"from is inclusive", index.Filter{From: mustTime(ts(10))}, true},
		{"from after creation", index.Filter{From: mustTime(ts(11))}, false},
		{"to is inclusive", index.Filter{To: mustTime(ts(10))}, true},
		{"to before creation", index.Filter{To: mustTime(ts(9))}, false},
		{"all together", index.Filter{Source: session.SourceTrigger, Namespace: "a", Proposal: "p1", From: mustTime(ts(0)), To: mustTime(ts(30))}, true},
		{"one failing field fails all", index.Filter{Source: session.SourceTrigger, Namespace: "a", Proposal: "p2"}, false},
	}
	for _, c := range cases {
		if got := c.f.Match(s); got != c.want {
			t.Errorf("%s: Match = %v, want %v", c.name, got, c.want)
		}
	}
}

func mustTime(s string) time.Time {
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return v
}

func TestReservedDocumentsNeverMatch(t *testing.T) {
	for _, id := range []string{"tri_alert", "usr_ann"} {
		if (index.Filter{}).Match(sum(id, ts(0), ts(0), nil)) {
			t.Fatalf("%s listed", id)
		}
	}
}

func many(n int) []session.Summary {
	out := make([]session.Summary, n)
	for i := range out {
		out[i] = sum(fmt.Sprintf("ses_%02d", i), ts(0), ts(59-i), nil)
	}
	index.Order(out)
	return out
}

func TestPageStopsAtSizeAndResumesWithoutGapOrRepeat(t *testing.T) {
	all := many(10)
	var seen []string
	var after *index.Cursor
	for pages := 0; ; pages++ {
		items, next, err := index.Page(all, index.Filter{}, after, 3, admitAll)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, ids(items)...)
		if next == nil {
			if pages != 3 {
				t.Fatalf("%d pages", pages+1)
			}
			break
		}
		if len(items) != 3 {
			t.Fatalf("page of %d with more to come", len(items))
		}
		after = next
	}
	if !slices.Equal(seen, ids(all)) {
		t.Fatalf("walked %v, want %v", seen, ids(all))
	}
}

func TestPageHasNoNextTokenWhenNothingMatchesAfterTheLastItem(t *testing.T) {
	all := many(3)
	items, next, err := index.Page(all, index.Filter{}, nil, 3, admitAll)
	if err != nil || len(items) != 3 || next != nil {
		t.Fatalf("items %d next %v err %v", len(items), next, err)
	}
}

func TestPageSkipsWhatAdmitRefusesAndStopsOnBudget(t *testing.T) {
	all := many(8)
	deny := map[string]bool{all[1].ID: true, all[2].ID: true}
	examined := 0
	items, next, err := index.Page(all, index.Filter{}, nil, 10, func(s session.Summary) (bool, error) {
		if examined == 5 {
			return false, index.ErrBudget
		}
		examined++
		return !deny[s.ID], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{all[0].ID, all[3].ID, all[4].ID}; !slices.Equal(ids(items), want) {
		t.Fatalf("items %v, want %v", ids(items), want)
	}
	if next == nil || next.ID != all[4].ID {
		t.Fatalf("next %v, want the last session examined, %s", next, all[4].ID)
	}
	rest, _, err := index.Page(all, index.Filter{}, next, 10, admitAll)
	if err != nil || !slices.Equal(ids(rest), ids(all[5:])) {
		t.Fatalf("resume %v %v", ids(rest), err)
	}
}

func TestPageAbortsOnAnyOtherAdmitError(t *testing.T) {
	boom := errors.New("boom")
	if _, _, err := index.Page(many(2), index.Filter{}, nil, 5, func(session.Summary) (bool, error) { return false, boom }); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
}

func TestPageCursorHoldsWhileSessionsAreUpdatedBetweenPages(t *testing.T) {
	all := many(6)
	first, next, err := index.Page(all, index.Filter{}, nil, 3, admitAll)
	if err != nil || next == nil {
		t.Fatalf("%v %v", err, next)
	}

	updated := slices.Clone(all)
	updated[0].LastActivityAt = "2026-01-01T13:00:00.000Z"
	updated[4].LastActivityAt = "2026-01-01T13:00:01.000Z"
	index.Order(updated)
	second, _, err := index.Page(updated, index.Filter{}, next, 10, admitAll)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range second {
		if slices.Contains(ids(first), s.ID) {
			t.Fatalf("%s listed on both pages", s.ID)
		}
	}
	want := []string{all[3].ID, all[5].ID}
	if !slices.Equal(ids(second), want) {
		t.Fatalf("second page %v, want %v (the updated, unseen session moved ahead of the cursor)", ids(second), want)
	}
}
