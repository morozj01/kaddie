package redact_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/redact"
)

// T32 (signatures): a planted corpus of each signature class yields no
// survivors, and a tag of that class where the secret was.
func TestT32_SignatureCorpusHasNoSurvivors(t *testing.T) {
	r := newRedactor(t, noCRDs)
	for _, path := range listFiles(t, repoPath("secrets"), ".txt") {
		class := strings.TrimSuffix(filepath.Base(path), ".txt")
		for i, entry := range entries(readFile(t, path)) {
			t.Run(fmt.Sprintf("%s/%d", class, i), func(t *testing.T) {
				text, planted := expand(t, seededRNG(path+fmt.Sprint(i)), entry)
				if len(planted) == 0 {
					t.Fatal("entry plants no secret")
				}
				out, err := r.RedactText(ctx, text)
				if err != nil {
					t.Fatal(err)
				}
				noSurvivors(t, planted, out)
				if !strings.Contains(out, "<redacted:"+class+":") {
					t.Errorf("no %s tag in:\n%s", class, out)
				}
				again, err := r.RedactText(ctx, out)
				if err != nil {
					t.Fatal(err)
				}
				if again != out {
					t.Errorf("a second pass changed the text:\n%s\n%s", out, again)
				}
			})
		}
	}
}

// T32 (non-secrets): service URLs without userinfo, private-key metadata and
// references to a Secret come back byte for byte.
func TestT32_NonSecretsSurviveUnchanged(t *testing.T) {
	r := newRedactor(t, noCRDs)
	for _, path := range listFiles(t, repoPath("nonsecrets"), ".txt") {
		for i, entry := range entries(readFile(t, path)) {
			t.Run(fmt.Sprintf("%s/%d", filepath.Base(path), i), func(t *testing.T) {
				out, err := r.RedactText(ctx, entry)
				if err != nil {
					t.Fatal(err)
				}
				if out != entry {
					t.Errorf("changed:\n%s\nto:\n%s", entry, out)
				}
			})
		}
	}
}

func TestT32_TruncatedPEMRedactsToTheEndOfTheText(t *testing.T) {
	r := newRedactor(t, noCRDs)
	out, err := r.RedactText(ctx, "before\n-----BEGIN PRIVATE KEY-----\nAAAA\nBBBB\nlast line of the chunk")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^before\n<redacted:pem:[0-9a-f]{8}>$`).MatchString(out) {
		t.Errorf("got %q", out)
	}
}

var tagRe = regexp.MustCompile(`<redacted:([a-z-]+):([0-9a-f]{8})>`)

func tagOf(t *testing.T, text string) string {
	t.Helper()
	m := tagRe.FindString(text)
	if m == "" {
		t.Fatalf("no tag in %q", text)
	}
	return m
}

func TestTags_EqualValuesGetEqualTagsEverywhere(t *testing.T) {
	r := newRedactor(t, noCRDs)
	const a, b = "pa55w0rd-one", "pa55w0rd-two"
	inURL, _ := r.RedactText(ctx, "dial postgres://app:"+a+"@db:5432/orders")
	inLog, _ := r.RedactText(ctx, "retry redis://:"+a+"@cache:6379 failed")
	other, _ := r.RedactText(ctx, "dial postgres://app:"+b+"@db:5432/orders")
	if tagOf(t, inURL) != tagOf(t, inLog) {
		t.Errorf("equal values got %s and %s", tagOf(t, inURL), tagOf(t, inLog))
	}
	if tagOf(t, inURL) == tagOf(t, other) {
		t.Errorf("different values got the same tag %s", tagOf(t, inURL))
	}
}

func TestTags_AreHMACsUnderTheInstallKeyNotPlainHashes(t *testing.T) {
	const value = "pa55w0rd-one"
	out, err := newRedactor(t, noCRDs).RedactText(ctx, "x postgres://app:"+value+"@db/o")
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, testKey)
	mac.Write([]byte(value))
	want := "<redacted:uri-password:" + hex.EncodeToString(mac.Sum(nil))[:8] + ">"
	if got := tagOf(t, out); got != want {
		t.Errorf("tag %s, want HMAC-SHA256 %s", got, want)
	}
	plain := sha256.Sum256([]byte(value))
	if strings.Contains(out, hex.EncodeToString(plain[:])[:8]) {
		t.Errorf("tag is the plain sha256: %s", out)
	}

	otherKey := newRedactorWith(t, redact.Config{Key: []byte(strings.Repeat("k", 40)), CRDs: noCRDs})
	out2, _ := otherKey.RedactText(ctx, "x postgres://app:"+value+"@db/o")
	if tagOf(t, out) == tagOf(t, out2) {
		t.Errorf("another install key gave the same tag %s", tagOf(t, out))
	}
}

func TestTags_CountPerClass(t *testing.T) {
	r := newRedactor(t, noCRDs)
	if _, err := r.RedactText(ctx, "a postgres://u:one11111@h/d and redis://:two22222@h"); err != nil {
		t.Fatal(err)
	}
	if got := redactions(t, r, redact.ClassURIPassword); got != 2 {
		t.Errorf("uri-password redactions = %v, want 2", got)
	}
}

func TestLoadKey(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if _, err := redact.LoadKey(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing key file loaded")
	}
	if _, err := redact.LoadKey(write("short", "too-short")); err == nil {
		t.Error("a short key loaded")
	}
	good := strings.Repeat("a1", 20)
	key, err := redact.LoadKey(write("good", good+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if string(key) != good {
		t.Errorf("key = %q, want the file's content without the newline", key)
	}
}

func TestNewRefusesAnEmptyKeyAndNoCRDSource(t *testing.T) {
	if _, err := redact.New(redact.Config{CRDs: noCRDs}); err == nil {
		t.Error("empty key accepted")
	}
	if _, err := redact.New(redact.Config{Key: testKey}); err == nil {
		t.Error("nil CRD source accepted")
	}
}
