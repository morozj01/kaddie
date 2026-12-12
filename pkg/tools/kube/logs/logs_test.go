package logs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/internal/kubetest"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/logs"
)

const limit = 1024

var (
	podT = kubetest.Readable("", "v1", "pods", "Pod", true)
	args = `{"namespace":"shop","pod":"web-1"}`
)

type source struct {
	body string
	err  error
	// opened records every request.
	ns, pod string
	opts    []corev1.PodLogOptions
}

func (s *source) Open(_ context.Context, ns, pod string, opts *corev1.PodLogOptions) (io.ReadCloser, error) {
	s.ns, s.pod = ns, pod
	s.opts = append(s.opts, *opts)
	if s.err != nil {
		return nil, s.err
	}
	return io.NopCloser(strings.NewReader(s.body)), nil
}

func deps(s *source, red logs.TextRedactor) (logs.Deps, *kubetest.Types) {
	ty := kubetest.NewTypes(podT)
	return logs.Deps{Source: s, Types: ty, Redactor: red, MaxResultBytes: limit}, ty
}

func run(t *testing.T, d logs.Deps, a string) (catalog.Result, error) {
	t.Helper()
	return kubetest.Run(logs.Tools(d), "get_pod_logs", a)
}

func TestGetPodLogs_BoundsTheAPICall(t *testing.T) {
	s := &source{body: "line\n"}
	d, _ := deps(s, kubetest.Redactor(t))
	if _, err := run(t, d, args); err != nil {
		t.Fatal(err)
	}
	o := s.opts[0]
	if s.ns != "shop" || s.pod != "web-1" || o.TailLines == nil || *o.TailLines != 200 || o.LimitBytes == nil || *o.LimitBytes != limit {
		t.Errorf("ns %s pod %s opts %+v", s.ns, s.pod, o)
	}
	if o.Container != "" || o.Previous || o.SinceSeconds != nil || o.Follow {
		t.Errorf("opts %+v asked for more than the call did", o)
	}

	if _, err := run(t, d, `{"namespace":"shop","pod":"web-1","container":"app","tailLines":500,"sinceSeconds":60,"previous":true}`); err != nil {
		t.Fatal(err)
	}
	o = s.opts[1]
	if o.Container != "app" || *o.TailLines != 500 || *o.SinceSeconds != 60 || !o.Previous || *o.LimitBytes != limit {
		t.Errorf("opts %+v", o)
	}
}

func TestGetPodLogs_LimitBytesIsTheDefault64KiBWhenUnset(t *testing.T) {
	s := &source{body: "x\n"}
	d, _ := deps(s, kubetest.Redactor(t))
	d.MaxResultBytes = 0
	if _, err := run(t, d, args); err != nil {
		t.Fatal(err)
	}
	if got := *s.opts[0].LimitBytes; got != 64<<10 {
		t.Errorf("limitBytes = %d, want 65536", got)
	}
}

func TestGetPodLogs_TailLinesAndSinceSecondsAreBoundedBySchema(t *testing.T) {
	d, _ := deps(&source{}, kubetest.Redactor(t))
	for name, a := range map[string]string{
		"tailLines 501":         `{"namespace":"shop","pod":"web-1","tailLines":501}`,
		"tailLines 0":           `{"namespace":"shop","pod":"web-1","tailLines":0}`,
		"tailLines -1":          `{"namespace":"shop","pod":"web-1","tailLines":-1}`,
		"sinceSeconds too long": `{"namespace":"shop","pod":"web-1","sinceSeconds":604801}`,
		"no pod":                `{"namespace":"shop"}`,
		"a bad container":       `{"namespace":"shop","pod":"web-1","container":"A/B"}`,
		"follow":                `{"namespace":"shop","pod":"web-1","follow":true}`,
	} {
		if _, err := run(t, d, a); kubetest.Reason(err) != "InvalidArguments" {
			t.Errorf("%s: err = %v, want InvalidArguments", name, err)
		}
	}
}

func TestGetPodLogs_AttributionNamesThePodAndItsNamespace(t *testing.T) {
	d, _ := deps(&source{body: "x\n"}, kubetest.Redactor(t))
	res, err := run(t, d, args)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[shop]" || len(res.Objects) != 1 {
		t.Fatalf("attribution = %+v", res.Attribution)
	}
	if o := res.Objects[0]; o.APIGroup != "" || o.Kind != "Pod" || o.Namespace != "shop" || o.Name != "web-1" {
		t.Errorf("object = %+v", o)
	}
	if res.ContentType != "text/plain" {
		t.Errorf("content type %q", res.ContentType)
	}
}

// T32 (logs): secrets planted in a log, one of them a PEM block spanning
// lines, never leave, and the rest of each line does.
func TestT32_PlantedSecretsInPodLogsNeverLeave(t *testing.T) {
	body := "starting\n" + kubetest.PlantedText() + "ready\n"
	d, _ := deps(&source{body: body}, kubetest.Redactor(t))
	d.MaxResultBytes = 4096
	res, err := run(t, d, args)
	if err != nil {
		t.Fatal(err)
	}
	if leaks := kubetest.Leaks(res.Content); len(leaks) > 0 {
		t.Errorf("planted secrets in the result: %q\n%s", leaks, res.Content)
	}
	for _, want := range []string{"starting\n", "connecting to postgres://app:<redacted:uri-password:", "ready\n", "<redacted:pem:"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("result lacks %q:\n%s", want, res.Content)
		}
	}
}

func TestGetPodLogs_AResultNeverExceedsTheLimit(t *testing.T) {
	line := strings.Repeat("a", 99) + "\n" // 100 bytes
	t.Run("a source that ignores limitBytes is cut at it, at a line", func(t *testing.T) {
		d, _ := deps(&source{body: strings.Repeat(line, 30)}, kubetest.Redactor(t)) // 3000 bytes
		res, err := run(t, d, args)
		if err != nil {
			t.Fatal(err)
		}
		head, body, _ := strings.Cut(res.Content, "\n")
		if !strings.Contains(head, "newest lines may be missing") || !strings.Contains(head, "fewer tailLines") {
			t.Errorf("the head doesn't say the log is cut: %q", head)
		}
		if len(res.Content) > limit || len(body)%100 != 0 || len(body) < 100 {
			t.Errorf("result is %d bytes (body %d), want whole lines and the note within %d", len(res.Content), len(body), limit)
		}
	})
	t.Run("a log of exactly limit bytes is still reported as possibly cut", func(t *testing.T) {
		d, _ := deps(&source{body: strings.Repeat("b", limit-1) + "\n"}, kubetest.Redactor(t))
		res, err := run(t, d, args)
		if err != nil || !strings.Contains(res.Content, "newest lines may be missing") {
			t.Errorf("content %.80q, err %v", res.Content, err)
		}
	})
	t.Run("a log under the limit has no note", func(t *testing.T) {
		d, _ := deps(&source{body: strings.Repeat(line, 5)}, kubetest.Redactor(t))
		res, err := run(t, d, args)
		if err != nil || res.Content != strings.Repeat(line, 5) {
			t.Errorf("content %q, err %v", res.Content, err)
		}
	})
}

// A cut can fall inside a secret. Redaction can't recognise half of one, so
// the cut line is dropped rather than returned.
func TestGetPodLogs_ACutThroughASecretReturnsNoPartOfIt(t *testing.T) {
	prefix := strings.Repeat("x", 9) + "\n"
	for cutAt := 4; cutAt < len(kubetest.Token); cutAt += 9 {
		body := prefix + "token=" + kubetest.Token + "\n" + prefix
		d, _ := deps(&source{body: body}, kubetest.Redactor(t))
		d.MaxResultBytes = len(prefix) + len("token=") + cutAt
		res, err := run(t, d, args)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(res.Content, "ghp_") || strings.Contains(res.Content, "token=") {
			t.Errorf("cut at %d bytes of the token: part of the line is in the result:\n%s", cutAt, res.Content)
		}
	}
}

func TestGetPodLogs_ALogWithNoNewlineAtTheLimitReturnsNothingOfIt(t *testing.T) {
	d, _ := deps(&source{body: strings.Repeat("y", 3*limit)}, kubetest.Redactor(t))
	res, err := run(t, d, args)
	if err != nil {
		t.Fatal(err)
	}
	head, body, _ := strings.Cut(res.Content, "\n")
	if !strings.Contains(head, "newest lines may be missing") || body != "" {
		t.Errorf("head %q, body %d bytes: a partial line was returned", head, len(body))
	}
}

func TestGetPodLogs_NotUTF8AndEmptyLogs(t *testing.T) {
	d, _ := deps(&source{body: "ok \xff\xfe bytes\n"}, kubetest.Redactor(t))
	res, err := run(t, d, args)
	if err != nil || res.Content != "ok \uFFFD bytes\n" {
		t.Errorf("content %q, err %v", res.Content, err)
	}
	d, _ = deps(&source{}, kubetest.Redactor(t))
	res, err = run(t, d, args)
	if err != nil || !strings.Contains(res.Content, "no log lines") {
		t.Errorf("empty log: content %q, err %v", res.Content, err)
	}
}

func TestGetPodLogs_RedactionFailureDropsTheLog(t *testing.T) {
	d, _ := deps(&source{body: kubetest.PlantedText()}, failer{})
	res, err := run(t, d, args)
	if !errors.Is(err, redact.ErrRedactionFailed) || res.Content != "" {
		t.Errorf("content %q, err %v", res.Content, err)
	}
}

type failer struct{}

func (failer) RedactText(context.Context, string) (string, error) {
	return "", redact.ErrRedactionFailed
}

func TestGetPodLogs_Errors(t *testing.T) {
	gr := schema.GroupResource{Resource: "pods"}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"the API server's 403 on pods/log", apierrors.NewForbidden(gr, "web-1", errors.New("denied")), "Forbidden"},
		{"no such pod", apierrors.NewNotFound(gr, "web-1"), "NotFound"},
		{"a container must be named", apierrors.NewBadRequest("a container name must be specified"), "InvalidArguments"},
		{"the kubelet is out of reach", errors.New("dial tcp 10.0.0.1:10250: connect: refused"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, ty := deps(&source{err: tc.err}, kubetest.Redactor(t))
			_, err := run(t, d, args)
			if err == nil || kubetest.Reason(err) != tc.want {
				t.Errorf("err = %v, want reason %q", err, tc.want)
			}
			if len(ty.DeniedTypes) != 0 {
				t.Errorf("a refused pods/log made discovery call pods %+v unreadable", ty.DeniedTypes)
			}
		})
	}
	t.Run("pods that aren't readable are refused without an API call", func(t *testing.T) {
		s := &source{}
		d, ty := deps(s, kubetest.Redactor(t))
		ty.SetStatus("", "Pod", "type-only")
		if _, err := run(t, d, args); kubetest.Reason(err) != "Forbidden" {
			t.Errorf("err = %v", err)
		}
		if len(s.opts) != 0 {
			t.Error("the API server was called")
		}
	})
}
