package metrics

import (
	"fmt"
	"slices"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// Samples returns every sample name a v1 metric exposes: the family itself,
// and for a histogram its _bucket, _sum and _count.
func Samples() map[string]string {
	out := map[string]string{}
	for _, ms := range V1 {
		for _, x := range ms {
			out[x.Name] = x.Name
			if x.Type == "histogram" {
				for _, suffix := range []string{"_bucket", "_sum", "_count"} {
					out[x.Name+suffix] = x.Name
				}
			}
		}
	}
	return out
}

// Check parses a PromQL expression and returns the metric names it selects,
// or an error naming the first thing wrong: a syntax error, a selector with
// no metric name, or a metric outside the v1 table.
func Check(expr string) ([]string, error) {
	e, err := parser.ParseExpr(expr)
	if err != nil {
		return nil, err
	}
	known := Samples()
	var names []string
	var bad error
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		if agg, ok := n.(*parser.AggregateExpr); ok {
			if err := checkGrouping(agg, known); err != nil {
				bad = err
			}
			return nil
		}
		vs, ok := n.(*parser.VectorSelector)
		if !ok {
			return nil
		}
		name := vs.Name
		if name == "" {
			for _, m := range vs.LabelMatchers {
				if m.Name == labels.MetricName && m.Type == labels.MatchEqual {
					name = m.Value
				}
			}
		}
		switch {
		case name == "":
			bad = fmt.Errorf("a selector has no metric name: %s", vs)
		case known[name] == "":
			bad = fmt.Errorf("%s is not a v1 metric (test/metrics/table.go)", name)
		default:
			for _, m := range vs.LabelMatchers {
				if m.Name != labels.MetricName && !labelsOf(known[name], name)[m.Name] {
					bad = fmt.Errorf("%s has no label %q", known[name], m.Name)
				}
			}
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		return nil
	})
	if bad != nil {
		return nil, bad
	}
	return names, nil
}

// scrapeLabels are what Prometheus adds to every series.
var scrapeLabels = []string{"job", "instance", "namespace", "pod", "container", "service", "endpoint"}

// labelsOf is the label set a sample of family carries: the table's, plus
// `le` on a histogram's buckets and the scrape labels.
func labelsOf(family, sample string) map[string]bool {
	out := map[string]bool{}
	for _, l := range scrapeLabels {
		out[l] = true
	}
	for _, ms := range V1 {
		for _, m := range ms {
			if m.Name != family {
				continue
			}
			for _, l := range m.Labels {
				out[l] = true
			}
			if m.Type == "histogram" && sample == family+"_bucket" {
				out["le"] = true
			}
		}
	}
	return out
}

// checkGrouping holds an aggregation's `by` labels to the labels of the
// metrics it aggregates.
func checkGrouping(agg *parser.AggregateExpr, known map[string]string) error {
	if len(agg.Grouping) == 0 {
		return nil
	}
	allowed := map[string]bool{}
	parser.Inspect(agg.Expr, func(n parser.Node, _ []parser.Node) error {
		if vs, ok := n.(*parser.VectorSelector); ok && known[vs.Name] != "" {
			for l := range labelsOf(known[vs.Name], vs.Name) {
				allowed[l] = true
			}
		}
		return nil
	})
	for _, l := range agg.Grouping {
		if !allowed[l] {
			return fmt.Errorf("%s groups by %q, which none of its metrics carries", agg.Op, l)
		}
	}
	return nil
}
