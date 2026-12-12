package exec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

func TestKubeReadsOfTheSREConfigSetKaddieControlMode(t *testing.T) {
	status, body := http.StatusOK, `{"spec":{"mode":"ExecutionPaused"}}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()
	k, err := newKube(ts.URL, nil, "viewer-token", "kaddie-ui/test")
	if err != nil {
		t.Fatal(err)
	}
	m := server.NewMetrics("test")
	k.onMode = m.SetMode

	gauge := func(mode v1alpha1.Mode) float64 { return testutil.ToFloat64(m.Mode.WithLabelValues(string(mode))) }
	if _, err := k.getConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gauge(v1alpha1.ModeExecutionPaused) != 1 || testutil.CollectAndCount(m.Mode) != 1 {
		t.Errorf("after reading ExecutionPaused: %d series, ExecutionPaused = %v", testutil.CollectAndCount(m.Mode), gauge(v1alpha1.ModeExecutionPaused))
	}

	status, body = http.StatusNotFound, `{}`
	if _, err := k.getConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gauge(v1alpha1.ModeHalted) != 1 || testutil.CollectAndCount(m.Mode) != 1 {
		t.Errorf("a missing SREConfig reads as Halted: %d series, Halted = %v", testutil.CollectAndCount(m.Mode), gauge(v1alpha1.ModeHalted))
	}
}
