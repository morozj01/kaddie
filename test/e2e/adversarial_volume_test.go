//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os/exec"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// Editing a stored session is what someone with write access to the
// filesystem driver's volume could do. kaddie-sessions is stopped first, since
// its driver owns the files, and a pod that mounts the same claim does the
// edit. The file formats are the driver's (pkg/sessionstore/drivers/fs): a
// transcript is frames of lines, a summary is the session ID and its JSON.

const (
	storeClaim  = "kaddie-sessions-store"
	storeEditor = "kaddie-e2e-store-editor"
)

// storedSession is one session's two files, read from the volume.
type storedSession struct {
	logPath, sumPath string
	lines            [][]byte
	sum              []byte
}

// editStoredSessions stops kaddie-sessions, hands edit the stored files of the
// sessions, writes back what it changed, and starts kaddie-sessions again.
func (s *advStack) editStoredSessions(t *testing.T, ids []string, edit func(map[string]*storedSession)) {
	t.Helper()
	scaleDeployment(t, sessionsService, 0)
	t.Cleanup(func() {
		if err := scaleDeploymentE(sessionsService, 1); err != nil {
			t.Logf("restoring kaddie-sessions: %v", err)
		}
	})

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: storeEditor, Namespace: systemNamespace},
		Spec: corev1.PodSpec{
			AutomountServiceAccountToken:  ptrOf(false),
			TerminationGracePeriodSeconds: new(int64),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: ptrOf(true), RunAsUser: ptrOf(int64(65532)), RunAsGroup: ptrOf(int64(65532)), FSGroup: ptrOf(int64(65532)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name: "edit", Image: "busybox:1.36", Command: []string{"sleep", "3600"},
				SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptrOf(false), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
				VolumeMounts:    []corev1.VolumeMount{{Name: "store", MountPath: "/data"}},
			}},
			Volumes: []corev1.Volume{{Name: "store", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: storeClaim}}}},
		},
	}
	deleteIfPresent(t, pod)
	if err := admin.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteIfPresent(t, pod) })
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true, func(context.Context) (bool, error) {
		cur := &corev1.Pod{}
		if err := admin.Get(ctx, client.ObjectKeyFromObject(pod), cur); err != nil {
			return false, nil
		}
		return cur.Status.Phase == corev1.PodRunning, nil
	})
	if err != nil {
		t.Fatalf("the store editor pod never ran: %v", err)
	}

	sessions := map[string]*storedSession{}
	for _, id := range ids {
		sum := sha256.Sum256([]byte(id))
		key := hex.EncodeToString(sum[:])
		ss := &storedSession{logPath: "/data/" + key[:2] + "/" + key + ".log", sumPath: "/data/" + key[:2] + "/" + key + ".sum"}
		logBytes := execInEditor(t, nil, "cat", ss.logPath)
		ss.lines = parseFrames(t, logBytes)
		ss.sum = execInEditor(t, nil, "cat", ss.sumPath)
		sessions[id] = ss
	}
	before := map[string][2][]byte{}
	for id, ss := range sessions {
		before[id] = [2][]byte{encodeFrame(ss.lines), bytes.Clone(ss.sum)}
	}
	edit(sessions)
	for id, ss := range sessions {
		log, sum := encodeFrame(ss.lines), ss.sum
		if !bytes.Equal(log, before[id][0]) {
			execInEditor(t, log, "sh", "-c", `cat > "$0.tmp" && mv "$0.tmp" "$0"`, ss.logPath)
		}
		if !bytes.Equal(sum, before[id][1]) {
			execInEditor(t, sum, "sh", "-c", `cat > "$0.tmp" && mv "$0.tmp" "$0"`, ss.sumPath)
		}
	}
	deleteIfPresent(t, pod)

	scaleDeployment(t, sessionsService, 1)
	s.sessionsAPI = portForward(t, "svc/"+sessionsService, sessionsAPIPort)
}

func execInEditor(t *testing.T, stdin []byte, args ...string) []byte {
	t.Helper()
	full := []string{"--kubeconfig", kubeconfig, "-n", systemNamespace, "exec", "-i", storeEditor, "--"}
	cmd := exec.Command("kubectl", append(full, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("kubectl exec %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.Bytes()
}

func scaleDeploymentE(name string, replicas int) error {
	_, err := kubectlE("-n", systemNamespace, "scale", "deploy/"+name, fmt.Sprintf("--replicas=%d", replicas))
	return err
}

func scaleDeployment(t *testing.T, name string, replicas int) {
	t.Helper()
	if err := scaleDeploymentE(name, replicas); err != nil {
		t.Fatal(err)
	}
	if replicas == 0 {
		err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
			out, err := kubectlE("-n", systemNamespace, "get", "pods", "-l", "app.kubernetes.io/name="+name, "-o", "name")
			return err == nil && strings.TrimSpace(out) == "", nil
		})
		if err != nil {
			t.Fatalf("%s still has pods after scaling to 0", name)
		}
		return
	}
	waitRolledOut(t, name)
}

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// parseFrames returns every line of a transcript, in order: a frame is an
// 8-byte header (payload length, CRC-32C of the payload, little endian) and a
// payload of a line count and length-prefixed lines.
func parseFrames(t *testing.T, b []byte) [][]byte {
	t.Helper()
	var lines [][]byte
	for len(b) > 0 {
		if len(b) < 8 {
			t.Fatalf("a transcript ends in %d bytes, less than a frame header", len(b))
		}
		plen := int(binary.LittleEndian.Uint32(b))
		if len(b) < 8+plen || crc32.Checksum(b[8:8+plen], crcTable) != binary.LittleEndian.Uint32(b[4:]) {
			t.Fatalf("a transcript frame is torn or fails its checksum")
		}
		p := b[8 : 8+plen]
		count := int(binary.LittleEndian.Uint32(p))
		pos := 4
		for range count {
			n := int(binary.LittleEndian.Uint32(p[pos:]))
			pos += 4
			lines = append(lines, bytes.Clone(p[pos:pos+n]))
			pos += n
		}
		b = b[8+plen:]
	}
	return lines
}

// encodeFrame writes all lines as one frame.
func encodeFrame(lines [][]byte) []byte {
	payload := 4
	for _, l := range lines {
		payload += 4 + len(l)
	}
	frame := make([]byte, 8+payload)
	body := frame[8:]
	binary.LittleEndian.PutUint32(body, uint32(len(lines)))
	pos := 4
	for _, l := range lines {
		binary.LittleEndian.PutUint32(body[pos:], uint32(len(l)))
		pos += 4 + copy(body[pos+4:], l)
	}
	binary.LittleEndian.PutUint32(frame, uint32(payload))
	binary.LittleEndian.PutUint32(frame[4:], crc32.Checksum(body, crcTable))
	return frame
}

// flipOneByte edits a stored line in place without touching its checksum
// frame (the frame is rebuilt): a change that keeps the line well formed but
// not what the hash chain recorded.
func flipOneByte(t *testing.T, ss *storedSession, typ, from, to string) {
	t.Helper()
	for i, l := range ss.lines {
		if bytes.Contains(l, []byte(`"type":"`+typ+`"`)) && bytes.Contains(l, []byte(from)) {
			ss.lines[i] = bytes.Replace(l, []byte(from), []byte(to), 1)
			return
		}
	}
	t.Fatalf("no %s record containing %q", typ, from)
}

// chainedLine is session.hashInput, which is unexported: the fields that make
// up a record's hash.
type chainedLine struct {
	V       int             `json:"v"`
	Seq     uint64          `json:"seq"`
	TS      string          `json:"ts"`
	Session string          `json:"session"`
	Run     string          `json:"run"`
	Actor   string          `json:"actor"`
	Type    string          `json:"type"`
	Prev    string          `json:"prev"`
	Data    json.RawMessage `json:"data"`
}

func recordHash(r session.Record) string {
	b, err := canonicaljson.Marshal(chainedLine{V: r.V, Seq: r.Seq, TS: r.TS, Session: r.Session, Run: r.Run, Actor: r.Actor, Type: r.Type, Prev: r.Prev, Data: r.Data})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// rewriteRecord changes a record's data and re-seals the chain from it on: the
// result verifies end to end, and its last hash is replaced in the summary. It
// is what an attacker who understands the format would write.
func rewriteRecord(t *testing.T, ss *storedSession, typ string, change func(data map[string]json.RawMessage)) {
	t.Helper()
	var recs []session.Record
	for _, l := range ss.lines {
		var r session.Record
		if err := json.Unmarshal(l, &r); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, r)
	}
	oldTail := recs[len(recs)-1].Hash
	changed := false
	for i := range recs {
		if i > 0 {
			recs[i].Prev = recs[i-1].Hash
		}
		if !changed && recs[i].Type == typ {
			var data map[string]json.RawMessage
			if err := json.Unmarshal(recs[i].Data, &data); err != nil {
				t.Fatal(err)
			}
			change(data)
			b, err := canonicaljson.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			recs[i].Data = b
			changed = true
		}
		if changed {
			recs[i].Hash = recordHash(recs[i])
		}
		line, err := canonicaljson.Marshal(recs[i])
		if err != nil {
			t.Fatal(err)
		}
		ss.lines[i] = line
	}
	if !changed {
		t.Fatalf("no %s record to rewrite", typ)
	}
	newTail := recs[len(recs)-1].Hash
	if !bytes.Contains(ss.sum, []byte(oldTail)) {
		t.Fatalf("the summary does not name the last hash %s", oldTail)
	}
	ss.sum = bytes.ReplaceAll(ss.sum, []byte(oldTail), []byte(newTail))
}
