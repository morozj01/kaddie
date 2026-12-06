package chart

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

var certificateSamples = []string{
	"issuer-kaddie-selfsigned.yaml",
	"certificate-kaddie-ca.yaml",
	"issuer-kaddie-ca.yaml",
	"certificate-kaddie-sessions-tls.yaml",
}

// TestT613_CertManagerRequired: in the default mode, rendering for a cluster
// without cert-manager.io/v1 fails naming cert-manager and renders nothing;
// tls.mode=existing renders there and renders no cert-manager object.
func TestT613_CertManagerRequired(t *testing.T) {
	out, err := helmTemplateNoCertManager(chartDir)
	if err == nil {
		t.Fatalf("rendered %d bytes without cert-manager.io/v1, want a failure", len(out))
	}
	if !strings.Contains(err.Error(), "cert-manager") {
		t.Errorf("error %q doesn't name cert-manager", err)
	}

	out, err = helmTemplateNoCertManager(chartDir, "--set", "tls.mode=existing")
	if err != nil {
		t.Fatalf("tls.mode=existing without cert-manager.io/v1: %v", err)
	}
	for _, o := range decode(t, out) {
		if strings.HasPrefix(o.GetAPIVersion(), "cert-manager.io/") {
			t.Errorf("tls.mode=existing renders %s/%s", o.GetKind(), o.GetName())
		}
	}
	if spec := podSpec(t, sessionsDeployment(t, "--set", "tls.mode=existing")); secretVolumes(spec)["tls"] != "kaddie-sessions-tls" {
		t.Errorf("tls.mode=existing: tls volume = %v, want the deployer's kaddie-sessions-tls", volumeNamed(spec, "tls"))
	}
}

// TestT613_CertificatesMatchSamples: the default mode renders the Issuers and
// Certificates of yaml-samples/certificates/, and the serving certificate of
// a component only when the component is enabled.
func TestT613_CertificatesMatchSamples(t *testing.T) {
	objs := render(t, chartDir)
	for _, file := range certificateSamples {
		want := sample(t, "certificates", file)
		got := find(objs, want.GetKind(), want.GetName())
		if got == nil {
			t.Errorf("%s: no %s/%s rendered", file, want.GetKind(), want.GetName())
			continue
		}
		if got.GetAPIVersion() != want.GetAPIVersion() || got.GetNamespace() != want.GetNamespace() {
			t.Errorf("%s: rendered %s in %q", file, got.GetAPIVersion(), got.GetNamespace())
		}
		if !reflect.DeepEqual(got.Object["spec"], want.Object["spec"]) {
			t.Errorf("%s: spec = %v, want %v", file, got.Object["spec"], want.Object["spec"])
		}
	}

	objs = render(t, chartDir, "--set", "sessions.enabled=false")
	if find(objs, "Certificate", "kaddie-sessions-tls") != nil {
		t.Error("sessions.enabled=false still renders the kaddie-sessions-tls Certificate")
	}
	if find(objs, "Issuer", "kaddie-ca") == nil {
		t.Error("sessions.enabled=false drops the kaddie-ca Issuer")
	}
}

// TestT613_RenderIsDeterministic: the chart generates no key material, so two
// renders with the same values are identical.
func TestT613_RenderIsDeterministic(t *testing.T) {
	gitopsModes(t, func(t *testing.T, _ bool, args []string) {
		first, err := helmTemplate(chartDir, args...)
		if err != nil {
			t.Fatal(err)
		}
		second, err := helmTemplate(chartDir, args...)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, second) {
			t.Error("two renders with the same values differ")
		}
	})
}

// TestT613_NoPodMountsTheCAKey: kaddie-sessions mounts only its own serving
// Secret, never kaddie-ca, whose tls.key only cert-manager reads.
func TestT613_NoPodMountsTheCAKey(t *testing.T) {
	spec := podSpec(t, sessionsDeployment(t))
	vols := secretVolumes(spec)
	if vols["tls"] != "kaddie-sessions-tls" {
		t.Errorf("tls volume = %v, want Secret kaddie-sessions-tls", volumeNamed(spec, "tls"))
	}
	for name, secret := range vols {
		if secret == "kaddie-ca" {
			t.Errorf("volume %s mounts the kaddie-ca Secret", name)
		}
	}
}

// secretVolumes maps each Secret volume of a pod spec to its Secret's name.
func secretVolumes(spec map[string]any) map[string]string {
	out := map[string]string{}
	vs, _ := spec["volumes"].([]any)
	for _, v := range vs {
		m := v.(map[string]any)
		if s, ok := m["secret"].(map[string]any); ok {
			out[m["name"].(string)], _ = s["secretName"].(string)
		}
	}
	return out
}
