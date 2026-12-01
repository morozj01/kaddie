package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// Class names what a tag replaced. Classes are the class label of
// kaddie_tools_redactions_total, so they never change meaning once released.
type Class string

// Signature classes (base §10.3, the string walker).
const (
	ClassPEM         Class = "pem"
	ClassJWT         Class = "jwt"
	ClassAuthHeader  Class = "auth-header"
	ClassURIPassword Class = "uri-password"
	ClassCloudKey    Class = "cloud-key"
)

// Rule classes: the key rule, the kind profiles and the schema targets.
const (
	// ClassKey: a value the key rule redacted under a map key, ConfigMap key
	// or name field that no more specific class covers.
	ClassKey        Class = "key"
	ClassAnnotation Class = "annotation"
	ClassEnv        Class = "env"
	ClassFlag       Class = "flag"
	ClassHeader     Class = "header"
	// ClassSecretData: a value whose keys are kept and every value replaced
	// (Secret data and stringData, GrafanaDatasource secureJsonData).
	ClassSecretData Class = "secret-data"
	// ClassBinaryData: a ConfigMap binaryData value.
	ClassBinaryData Class = "binary-data"
	// ClassWebhookURL: an AlertmanagerConfig receiver URL, replaced whole.
	ClassWebhookURL Class = "webhook-url"
	// ClassSchema: a custom resource field its CRD schema marks as a target.
	ClassSchema Class = "schema"
	// ClassUnparsed: an embedded YAML document a profile must parse that
	// doesn't parse, replaced whole.
	ClassUnparsed Class = "unparsed"
)

// tagPattern matches a whole tag. The walker leaves a tag alone, so a value a
// profile already replaced isn't tagged again under its key.
var tagPattern = regexp.MustCompile(`^<redacted:[a-z-]+:[0-9a-f]{8}>$`)

// run is the state of one redaction: the key and the tags it made, by class.
type run struct {
	key    []byte
	counts map[Class]int
	// kept holds the paths a profile keeps (path.String form). A kept value
	// and everything beneath it take the signatures only: no key rule,
	// entropy test or schema target.
	kept map[string]bool
}

func (r *Redactor) newRun() *run {
	return &run{key: r.key, counts: map[Class]int{}, kept: map[string]bool{}}
}

// tag returns <redacted:{class}:{hmac8}> for raw: the first 8 hex characters
// of HMAC-SHA256 over raw under the install key. Equal values get equal tags.
func (s *run) tag(class Class, raw string) string {
	s.counts[class]++
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(raw))
	return "<redacted:" + string(class) + ":" + hex.EncodeToString(m.Sum(nil))[:8] + ">"
}
