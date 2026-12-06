// Package logs serves get_pod_logs (base §10.2, kaddie-tools tab §12.2): the
// tail of one container's log, bounded twice (tailLines ≤ 500 and limitBytes =
// maxResultBytes, both on the API call itself) and redacted as one chunk, so a
// PEM block spanning lines is caught whole (base §10.3). limitBytes keeps the
// start of the tail window, so a log cut by it loses its newest lines; the
// result says so at its head and tells the model how to narrow the read.
package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/attribution"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
	"github.com/morozj01/kaddie/pkg/tools/kube/readable"
)

const (
	// MaxTailLines is get_pod_logs' ceiling (base §10.2).
	MaxTailLines     = 500
	defaultTailLines = 200
	// MaxSinceSeconds is a week: older lines have rotated away on any
	// realistic node.
	MaxSinceSeconds = 7 * 24 * 3600

	description = "Return the end of one container's log, redacted. `namespace` and `pod` are required; " +
		"`container` is required when the pod has several. `tailLines` is at most 500 (default 200). " +
		"`sinceSeconds` keeps only lines newer than that. `previous` reads the last terminated instance of the container, " +
		"which is where a crash shows. The result holds at most maxResultBytes of text; when the log is longer " +
		"the first line says that the newest lines may be missing: ask for fewer tailLines or a shorter sinceSeconds."

	// defaultMaxResultBytes is the value of maxResultBytes when it is unset.
	defaultMaxResultBytes = 64 << 10

	labelPattern = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	namePattern  = `^[A-Za-z0-9][-A-Za-z0-9_.:]*$`
)

// Source opens a container's log.
type Source interface {
	Open(ctx context.Context, namespace, pod string, opts *corev1.PodLogOptions) (io.ReadCloser, error)
}

// KubeSource reads logs through the API server's pods/log.
type KubeSource struct{ Client kubernetes.Interface }

func (k KubeSource) Open(ctx context.Context, namespace, pod string, opts *corev1.PodLogOptions) (io.ReadCloser, error) {
	return k.Client.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
}

// TextRedactor is pkg/redact's RedactText.
type TextRedactor interface {
	RedactText(ctx context.Context, text string) (string, error)
}

// Deps are what get_pod_logs needs.
type Deps struct {
	Source   Source
	Types    readable.Types
	Redactor TextRedactor
	// MaxResultBytes is tools.defaults.limits.maxResultBytes, which the
	// server applies to every result; the log read is bounded by it too.
	// Zero means 64 KiB.
	MaxResultBytes int
}

// Tools returns get_pod_logs.
func Tools(d Deps) []catalog.Builtin {
	if d.MaxResultBytes <= 0 {
		d.MaxResultBytes = defaultMaxResultBytes
	}
	return []catalog.Builtin{{
		Def: api.ToolDef{
			WireName:    "get_pod_logs",
			Description: description,
			InputSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"namespace":{"type":"string","minLength":1,"maxLength":63,"pattern":"` + labelPattern + `"},` +
				`"pod":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + namePattern + `"},` +
				`"container":{"type":"string","minLength":1,"maxLength":63,"pattern":"` + labelPattern + `"},` +
				`"tailLines":{"type":"integer","minimum":1,"maximum":` + fmt.Sprint(MaxTailLines) + `,"description":"Default ` + fmt.Sprint(defaultTailLines) + `."},` +
				`"sinceSeconds":{"type":"integer","minimum":1,"maximum":` + fmt.Sprint(MaxSinceSeconds) + `},` +
				`"previous":{"type":"boolean"}},` +
				`"required":["namespace","pod"]}`),
		},
		Handle: d.get,
	}}
}

type args struct {
	Namespace    string `json:"namespace"`
	Pod          string `json:"pod"`
	Container    string `json:"container"`
	TailLines    int64  `json:"tailLines"`
	SinceSeconds int64  `json:"sinceSeconds"`
	Previous     bool   `json:"previous"`
}

func (d Deps) get(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a args
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	if _, err := d.Types.ResolveReadable(ctx, "pods", readable.Core()); err != nil {
		return catalog.Result{}, err
	}
	if a.TailLines == 0 {
		a.TailLines = defaultTailLines
	}
	limit := int64(d.MaxResultBytes)
	opts := &corev1.PodLogOptions{Container: a.Container, Previous: a.Previous, TailLines: &a.TailLines, LimitBytes: &limit}
	if a.SinceSeconds > 0 {
		opts.SinceSeconds = &a.SinceSeconds
	}
	// pods/log is a subresource of its own: a 403 here doesn't make pods
	// unreadable, so discovery isn't told.
	stream, err := d.Source.Open(ctx, a.Namespace, a.Pod, opts)
	if err != nil {
		return catalog.Result{}, readable.KubeError(err, nil)
	}
	defer stream.Close()
	// One byte past the limit shows a source that ignored limitBytes.
	raw, err := io.ReadAll(io.LimitReader(stream, limit+1))
	if err != nil {
		return catalog.Result{}, readable.KubeError(err, nil)
	}
	text, cut := bound(raw, limit)
	text, err = d.Redactor.RedactText(ctx, text)
	if err != nil {
		return catalog.Result{}, err
	}
	switch {
	case cut:
		// The note counts toward the same limit as the lines: lines go,
		// never the note.
		note := fmt.Sprintf("[kaddie-tools: this log is at least %d bytes long, so its newest lines may be missing. Ask for fewer tailLines or a shorter sinceSeconds.]\n", limit)
		text = note + wholeLines(text, int(limit)-len(note))
	case text == "":
		text = "[kaddie-tools: the container wrote no log lines in this window.]"
	}
	ref := session.ObjectRef{Kind: "Pod", Namespace: a.Namespace, Name: a.Pod}
	return catalog.Result{ContentType: "text/plain", Content: text, Attribution: attribution.Object(ref, true)}, nil
}

// bound turns what was read into valid UTF-8 of at most limit bytes. A log
// that reached limit bytes ends in a line the API server may have cut in the
// middle; that line is dropped, because redaction can't recognise half of a
// secret and the half would reach the model.
func bound(raw []byte, limit int64) (text string, cut bool) {
	if int64(len(raw)) >= limit {
		cut = true
		raw = raw[:min(int64(len(raw)), limit)]
		raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	}
	return strings.ToValidUTF8(string(raw), "�"), cut
}

// wholeLines keeps the first lines of text that fit in room bytes.
func wholeLines(text string, room int) string {
	if len(text) <= room {
		return text
	}
	return text[:strings.LastIndexByte(text[:max(room, 0)], '\n')+1]
}
