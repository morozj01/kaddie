package chart

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

const (
	zeroDigest   = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	customDriver = "--set=sessions.store.driver=custom"
)

var customImageArgs = []string{
	customDriver,
	"--set=sessions.store.custom.image.repository=registry.example.com/kaddie-store-foo",
	"--set=sessions.store.custom.image.digest=" + zeroDigest,
}

func sessionsDeployment(t *testing.T, args ...string) *unstructured.Unstructured {
	t.Helper()
	d := find(render(t, chartDir, args...), "Deployment", "kaddie-sessions")
	if d == nil {
		t.Fatal("no kaddie-sessions Deployment rendered")
	}
	return d
}

func podSpec(t *testing.T, d *unstructured.Unstructured) map[string]any {
	t.Helper()
	spec, found, err := unstructured.NestedMap(d.Object, "spec", "template", "spec")
	if err != nil || !found {
		t.Fatalf("no pod spec: %v", err)
	}
	return spec
}

func containerNamed(t *testing.T, spec map[string]any, name string) map[string]any {
	t.Helper()
	cs, _ := spec["containers"].([]any)
	for _, c := range cs {
		if m := c.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("no container %q", name)
	return nil
}

func volumeNamed(spec map[string]any, name string) map[string]any {
	vs, _ := spec["volumes"].([]any)
	for _, v := range vs {
		if m := v.(map[string]any); m["name"] == name {
			return m
		}
	}
	return nil
}

func mountedVolumes(c map[string]any) []string {
	var names []string
	ms, _ := c["volumeMounts"].([]any)
	for _, m := range ms {
		names = append(names, m.(map[string]any)["name"].(string))
	}
	return names
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestHS12_SingleReplicaChart: at one replica the chart renders no PDB and
// uses Recreate; two replicas with the filesystem driver are refused, and a
// networked driver at two replicas gets the PDB, spreading and a rolling update.
func TestHS12_SingleReplicaChart(t *testing.T) {
	gitopsModes(t, func(t *testing.T, _ bool, args []string) {
		objs := render(t, chartDir, args...)
		if find(objs, "PodDisruptionBudget", "kaddie-sessions") != nil {
			t.Error("a PodDisruptionBudget is rendered at replicas 1")
		}
		d := find(objs, "Deployment", "kaddie-sessions")
		if d == nil {
			t.Fatal("no kaddie-sessions Deployment")
		}
		if r := nestedInt(d.Object, "spec", "replicas"); r != 1 {
			t.Errorf("replicas = %d, want 1", r)
		}
		if s, _, _ := unstructured.NestedString(d.Object, "spec", "strategy", "type"); s != "Recreate" {
			t.Errorf("strategy = %q, want Recreate with the filesystem driver", s)
		}
		if _, found := podSpec(t, d)["topologySpreadConstraints"]; found {
			t.Error("topologySpreadConstraints rendered at replicas 1")
		}
	})

	_, err := helmTemplate(chartDir, "--set", "sessions.replicas=2")
	if err == nil {
		t.Fatal("replicas 2 with the filesystem driver rendered, want a refusal")
	}
	for _, want := range []string{"sessions.replicas", "filesystem", "must be 1"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q doesn't contain %q", err, want)
		}
	}

	args := append([]string{"--set", "sessions.replicas=2"}, customImageArgs...)
	objs := render(t, chartDir, args...)
	pdb := find(objs, "PodDisruptionBudget", "kaddie-sessions")
	if pdb == nil {
		t.Fatal("no PDB at replicas 2 with a networked driver")
	}
	if m := nestedInt(pdb.Object, "spec", "minAvailable"); m != 1 {
		t.Errorf("minAvailable = %d, want 1", m)
	}
	d := find(objs, "Deployment", "kaddie-sessions")
	if s, _, _ := unstructured.NestedString(d.Object, "spec", "strategy", "type"); s != "RollingUpdate" {
		t.Errorf("strategy = %q, want RollingUpdate", s)
	}
	if mu := nestedInt(d.Object, "spec", "strategy", "rollingUpdate", "maxSurge"); mu != 1 {
		t.Errorf("maxSurge = %d, want 1", mu)
	}
	if tsc, _ := podSpec(t, d)["topologySpreadConstraints"].([]any); len(tsc) != 2 {
		t.Errorf("topologySpreadConstraints = %d, want hostname and zone", len(tsc))
	}
	off := append(slices.Clone(args), "--set", "sessions.pdb.enabled=false")
	if find(render(t, chartDir, off...), "PodDisruptionBudget", "kaddie-sessions") != nil {
		t.Error("PDB rendered with sessions.pdb.enabled=false")
	}
}

type policyRule struct {
	peers []map[string]any
	ports []int64
}

func policyRules(t *testing.T, np *unstructured.Unstructured, dir string) []policyRule {
	t.Helper()
	raw, _, _ := unstructured.NestedSlice(np.Object, "spec", dir)
	peerKey := "from"
	if dir == "egress" {
		peerKey = "to"
	}
	var rules []policyRule
	for _, r := range raw {
		m := r.(map[string]any)
		var rule policyRule
		for _, p := range m[peerKey].([]any) {
			rule.peers = append(rule.peers, p.(map[string]any))
		}
		for _, p := range m["ports"].([]any) {
			rule.ports = append(rule.ports, toInt64(p.(map[string]any)["port"]))
		}
		rules = append(rules, rule)
	}
	return rules
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return -1
}

func isSessionsPeer(p map[string]any) bool {
	ps, ok := p["podSelector"].(map[string]any)
	if !ok || len(p) != 1 {
		return false
	}
	return reflect.DeepEqual(ps["matchLabels"], map[string]any{"app.kubernetes.io/name": "kaddie-sessions"})
}

func sessionsPorts(t *testing.T, np *unstructured.Unstructured, dir string) []int64 {
	t.Helper()
	var ports []int64
	for _, r := range policyRules(t, np, dir) {
		for _, p := range r.peers {
			if isSessionsPeer(p) {
				ports = append(ports, r.ports...)
			}
		}
	}
	return ports
}

// TestHS12_NetworkPolicySessionsToSessions: kaddie-sessions pods reach each
// other on the API port only, plus the webhook port when webhooks are enabled.
func TestHS12_NetworkPolicySessionsToSessions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		want     []int64
		webhooks bool
	}{
		{"webhooks off", nil, []int64{8443}, false},
		{"webhooks on", []string{"--set", "sessions.webhooks.enabled=true"}, []int64{8443, 9443}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			np := find(render(t, chartDir, tc.args...), "NetworkPolicy", "kaddie-sessions")
			if np == nil {
				t.Fatal("no kaddie-sessions NetworkPolicy")
			}
			for _, dir := range []string{"ingress", "egress"} {
				if got := sessionsPorts(t, np, dir); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("%s with kaddie-sessions pods on ports %v, want %v", dir, got, tc.want)
				}
				if tc.webhooks {
					continue
				}
				for _, r := range policyRules(t, np, dir) {
					for _, p := range r.ports {
						if p == 9443 {
							t.Errorf("%s rule opens 9443 with webhooks disabled", dir)
						}
					}
				}
			}
		})
	}
}

func TestSessionsNetworkPolicyIngressAndEgress(t *testing.T) {
	np := find(render(t, chartDir), "NetworkPolicy", "kaddie-sessions")
	if np == nil {
		t.Fatal("no kaddie-sessions NetworkPolicy")
	}
	var uiAgent, scrape bool
	for _, r := range policyRules(t, np, "ingress") {
		names := map[string]bool{}
		for _, p := range r.peers {
			if ps, ok := p["podSelector"].(map[string]any); ok {
				ml := ps["matchLabels"].(map[string]any)
				names[ml["app.kubernetes.io/name"].(string)] = true
			}
			if _, ok := p["namespaceSelector"]; ok && reflect.DeepEqual(r.ports, []int64{9090}) {
				scrape = true
			}
		}
		if names["kaddie-ui"] && names["kaddie-agent"] && reflect.DeepEqual(r.ports, []int64{8443}) {
			uiAgent = true
		}
	}
	if !uiAgent {
		t.Error("no ingress on 8443 from kaddie-ui and kaddie-agent")
	}
	if !scrape {
		t.Error("no ingress on 9090 from the scrape namespace")
	}
	egress := policyRules(t, np, "egress")
	var api, dns bool
	for _, r := range egress {
		if reflect.DeepEqual(r.ports, []int64{443, 6443}) {
			api = true
		}
		if reflect.DeepEqual(r.ports, []int64{53, 53}) {
			dns = true
		}
	}
	if !api || !dns {
		t.Errorf("egress lacks the kube-apiserver (%v) or DNS (%v) rule", api, dns)
	}
	if len(egress) != 3 {
		t.Errorf("egress has %d rules, want kube-apiserver, DNS and kaddie-sessions", len(egress))
	}

	const rule = `--set-json=sessions.store.custom.egress=[{"to":[{"ipBlock":{"cidr":"10.9.0.0/16"}}],"ports":[{"protocol":"TCP","port":5432}]}]`
	np = find(render(t, chartDir, append([]string{rule}, customImageArgs...)...), "NetworkPolicy", "kaddie-sessions")
	var declared bool
	for _, r := range policyRules(t, np, "egress") {
		if reflect.DeepEqual(r.ports, []int64{5432}) {
			declared = true
		}
	}
	if !declared {
		t.Error("the custom driver's declared egress is missing")
	}
}

// TestHS12_DriverSidecarIsolation: the token, store Secret and store volume
// reach only the containers meant to hold them.
func TestHS12_DriverSidecarIsolation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		storeVol  string
		storeKind string
	}{
		{"filesystem", nil, "store-data", "persistentVolumeClaim"},
		{"custom", customImageArgs, "store-credentials", "secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := podSpec(t, sessionsDeployment(t, tc.args...))
			if spec["automountServiceAccountToken"] != false {
				t.Error("automountServiceAccountToken is not false")
			}
			sess := containerNamed(t, spec, "kaddie-sessions")
			side := containerNamed(t, spec, "store-driver")

			if !contains(mountedVolumes(sess), "sa-token") {
				t.Error("kaddie-sessions doesn't mount the projected token")
			}
			if contains(mountedVolumes(side), "sa-token") {
				t.Error("the driver sidecar mounts the ServiceAccount token")
			}
			if !contains(mountedVolumes(side), tc.storeVol) {
				t.Errorf("the sidecar doesn't mount %s", tc.storeVol)
			}
			if contains(mountedVolumes(sess), tc.storeVol) {
				t.Errorf("kaddie-sessions mounts %s", tc.storeVol)
			}
			if v := volumeNamed(spec, tc.storeVol); v == nil || v[tc.storeKind] == nil {
				t.Errorf("volume %s is not a %s", tc.storeVol, tc.storeKind)
			}
			for _, v := range []string{"store-data", "store-credentials"} {
				if v != tc.storeVol && volumeNamed(spec, v) != nil {
					t.Errorf("unused store volume %s rendered", v)
				}
			}
			for _, vol := range spec["volumes"].([]any) {
				m := vol.(map[string]any)
				name := m["name"].(string)
				if m["secret"] != nil && name != "tls" && contains(mountedVolumes(sess), name) {
					t.Errorf("kaddie-sessions mounts credential volume %s", name)
				}
			}
			if !contains(mountedVolumes(sess), "store-socket") || !contains(mountedVolumes(side), "store-socket") {
				t.Error("the store socket isn't shared by both containers")
			}
			if contains(mountedVolumes(side), "tls") || contains(mountedVolumes(side), "config") {
				t.Error("the sidecar mounts the TLS Secret or the config")
			}
			sock := volumeNamed(spec, "store-socket")["emptyDir"].(map[string]any)
			if sock["medium"] != "Memory" {
				t.Errorf("store-socket medium = %v, want Memory", sock["medium"])
			}
			for _, c := range []map[string]any{sess, side} {
				sc := c["securityContext"].(map[string]any)
				if sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true || sc["runAsNonRoot"] != true {
					t.Errorf("%s securityContext not restricted: %v", c["name"], sc)
				}
			}
		})
	}
}

func TestSessionsArgsPortsAndProbes(t *testing.T) {
	spec := podSpec(t, sessionsDeployment(t))
	sess := containerNamed(t, spec, "kaddie-sessions")
	side := containerNamed(t, spec, "store-driver")
	if got, want := fmt.Sprint(sess["args"]), "[--config=/etc/kaddie-sessions/config.yaml --leader-elect --lease-name=kaddie-sessions-leader]"; got != want {
		t.Errorf("kaddie-sessions args = %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(side["args"]), "[--socket=/var/run/kaddie/store/store.sock --root=/var/lib/kaddie/store]"; got != want {
		t.Errorf("sidecar args = %s, want %s", got, want)
	}
	for probe, path := range map[string]string{"readinessProbe": "/readyz", "livenessProbe": "/livez"} {
		hg := sess[probe].(map[string]any)["httpGet"].(map[string]any)
		if hg["path"] != path || hg["port"] != "metrics" {
			t.Errorf("%s = %v, want %s on the metrics port", probe, hg, path)
		}
	}
	ports := func(args ...string) string {
		c := containerNamed(t, podSpec(t, sessionsDeployment(t, args...)), "kaddie-sessions")
		var names []string
		for _, p := range c["ports"].([]any) {
			names = append(names, p.(map[string]any)["name"].(string))
		}
		return fmt.Sprint(names)
	}
	if got := ports(); got != "[api metrics]" {
		t.Errorf("ports = %s, want api and metrics", got)
	}
	if got := ports("--set", "sessions.webhooks.enabled=true"); got != "[api webhooks metrics]" {
		t.Errorf("ports with webhooks = %s", got)
	}
	d := sessionsDeployment(t, "--set", "sessions.terminationGracePeriodSeconds=60")
	if g := nestedInt(d.Object, "spec", "template", "spec", "terminationGracePeriodSeconds"); g != 60 {
		t.Errorf("terminationGracePeriodSeconds = %d, want 60", g)
	}
}

func TestSessionsTLSAndWebhookSecrets(t *testing.T) {
	spec := podSpec(t, sessionsDeployment(t, "--set", "sessions.tls.secretName=my-tls"))
	tls := volumeNamed(spec, "tls")["secret"].(map[string]any)
	if tls["secretName"] != "my-tls" {
		t.Errorf("tls secret = %v", tls)
	}
	if volumeNamed(spec, "webhook-kaddie-webhook-alertmanager") != nil {
		t.Error("webhook Secret mounted with webhooks disabled")
	}
	spec = podSpec(t, sessionsDeployment(t, "--set", "sessions.webhooks.enabled=true"))
	if volumeNamed(spec, "webhook-kaddie-webhook-alertmanager") == nil {
		t.Error("alertmanager webhook Secret not a volume with webhooks enabled")
	}
	if !contains(mountedVolumes(containerNamed(t, spec, "kaddie-sessions")), "webhook-kaddie-webhook-alertmanager") {
		t.Error("kaddie-sessions doesn't mount the webhook Secret")
	}
	objs := render(t, chartDir)
	if find(objs, "Service", "kaddie-sessions-webhooks") != nil {
		t.Error("webhooks Service rendered with webhooks disabled")
	}
	if find(render(t, chartDir, "--set", "sessions.webhooks.enabled=true"), "Service", "kaddie-sessions-webhooks") == nil {
		t.Error("no webhooks Service with webhooks enabled")
	}
	svc := find(objs, "Service", "kaddie-sessions")
	ports, _, _ := unstructured.NestedSlice(svc.Object, "spec", "ports")
	if len(ports) != 1 || toInt64(ports[0].(map[string]any)["port"]) != 8443 {
		t.Errorf("Service ports = %v, want 8443", ports)
	}
}

func TestSessionsFilesystemVolumeClaim(t *testing.T) {
	pvc := find(render(t, chartDir, "--set", "sessions.store.filesystem.size=50Gi",
		"--set", "sessions.store.filesystem.storageClass=fast"), "PersistentVolumeClaim", "kaddie-sessions-store")
	if pvc == nil {
		t.Fatal("no PersistentVolumeClaim with the filesystem driver")
	}
	modes, _, _ := unstructured.NestedStringSlice(pvc.Object, "spec", "accessModes")
	if fmt.Sprint(modes) != "[ReadWriteOnce]" {
		t.Errorf("accessModes = %v", modes)
	}
	if sz, _, _ := unstructured.NestedString(pvc.Object, "spec", "resources", "requests", "storage"); sz != "50Gi" {
		t.Errorf("size = %q", sz)
	}
	if sc, _, _ := unstructured.NestedString(pvc.Object, "spec", "storageClassName"); sc != "fast" {
		t.Errorf("storageClassName = %q", sc)
	}
	if find(render(t, chartDir, customImageArgs...), "PersistentVolumeClaim", "kaddie-sessions-store") != nil {
		t.Error("a PVC is rendered for the custom driver")
	}
}

// TestHS12_ChartRefusals: each chart validation rule fails with a message
// naming the value.
func TestHS12_ChartRefusals(t *testing.T) {
	const digest = "--set=sessions.image.digest="
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"sessions image without digest", []string{digest}, []string{"sessions.image", "sha256 digest"}},
		{"sessions image tag", []string{digest + "latest"}, []string{"sessions.image", "tags are refused"}},
		{"filesystem image without digest", []string{"--set=sessions.store.filesystem.image.digest="}, []string{"sessions.store.filesystem.image", "sha256 digest"}},
		{"custom image without digest", []string{customDriver, "--set=sessions.store.custom.image.repository=r.example.com/x"}, []string{"sessions.store.custom.image", "sha256 digest"}},
		{"retentionDays 0", []string{"--set=sessions.retentionDays=0"}, []string{"sessions.retentionDays", "1 and 3650"}},
		{"retentionDays 3651", []string{"--set=sessions.retentionDays=3651"}, []string{"sessions.retentionDays", "1 and 3650"}},
		{"leaseSeconds 29", []string{"--set=sessions.budgets.run.leaseSeconds=29"}, []string{"sessions.budgets.run.leaseSeconds", "at least 30"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := helmTemplate(chartDir, tc.args...)
			if err == nil {
				t.Fatal("rendered, want a refusal")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q doesn't contain %q", err, w)
				}
			}
		})
	}

	for _, ok := range [][]string{
		{"--set=sessions.retentionDays=1"},
		{"--set=sessions.retentionDays=3650"},
		{"--set=sessions.budgets.run.leaseSeconds=30"},
	} {
		if _, err := helmTemplate(chartDir, ok...); err != nil {
			t.Errorf("%v refused: %v", ok, err)
		}
	}
}

// TestSessionsConfigMapMatchesSection4: config.yaml carries every Session
// Store §4 key with its default, and values flow through to it.
func TestSessionsConfigMapMatchesSection4(t *testing.T) {
	load := func(args ...string) map[string]any {
		cm := find(render(t, chartDir, args...), "ConfigMap", "kaddie-sessions")
		if cm == nil {
			t.Fatal("no kaddie-sessions ConfigMap")
		}
		raw, _, _ := unstructured.NestedString(cm.Object, "data", "config.yaml")
		var cfg map[string]any
		if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatalf("config.yaml doesn't parse: %v", err)
		}
		return cfg
	}
	want := map[string]any{
		"api": map[string]any{
			"port": 8443.0, "claimMaxWait": "30s",
			"follow":       map[string]any{"maxStreamsPerUser": 20.0, "maxStreams": 1000.0, "bufferRecords": 1000.0, "keepalive": "15s"},
			"list":         map[string]any{"maxPageSize": 200.0, "maxAccessReviewsPerRequest": 200.0},
			"dedupeWindow": "10m",
		},
		"caches":         map[string]any{"tokenReviewTTL": "60s", "accessReviewTTL": "60s"},
		"leaderElection": map[string]any{"leaseDuration": "15s", "renewDeadline": "10s", "retryPeriod": "2s"},
		"store":          map[string]any{"driver": "filesystem", "socket": "/var/run/kaddie/store/store.sock"},
		"retentionDays":  nil,
		"budgets": map[string]any{
			"run":    map[string]any{"maxAttempts": 3.0, "leaseSeconds": 60.0},
			"global": map[string]any{"maxConcurrentRuns": 4.0, "triggered": map[string]any{"maxRunsPerDay": 200.0}},
		},
		"quotas": map[string]any{"human": map[string]any{"startsPerHour": 20.0}},
		"webhooks": map[string]any{
			"enabled": false, "port": 9443.0, "rateLimitPerMinute": 60.0,
			"secrets": []any{"kaddie-webhook-alertmanager"},
		},
		"proposals":         map[string]any{"expirySeconds": 0.0},
		"proposalRetention": map[string]any{"interval": "15m", "retention": "720h"},
		"triggers": map[string]any{
			"celCostLimit": 1000000.0, "celTimeout": "100ms", "resync": "60s",
			"statusMinInterval": "10s", "maxInstancesPerTrigger": 10000.0,
		},
	}
	if got := load(); !reflect.DeepEqual(got, want) {
		t.Errorf("config.yaml = %v\nwant %v", got, want)
	}

	over := load("--set", "sessions.retentionDays=30", "--set", "sessions.api.follow.maxStreams=5",
		"--set", "proposals.expirySeconds=3600")
	if over["retentionDays"] != 30.0 {
		t.Errorf("retentionDays = %v, want 30", over["retentionDays"])
	}
	if ms := over["api"].(map[string]any)["follow"].(map[string]any)["maxStreams"]; ms != 5.0 {
		t.Errorf("api.follow.maxStreams = %v, want 5", ms)
	}
	if e := over["proposals"].(map[string]any)["expirySeconds"]; e != 3600.0 {
		t.Errorf("proposals.expirySeconds = %v, want 3600", e)
	}
}

func TestSessionsPodRollsOnConfigChange(t *testing.T) {
	sum := func(args ...string) string {
		d := sessionsDeployment(t, args...)
		s, _, _ := unstructured.NestedString(d.Object, "spec", "template", "metadata", "annotations", "checksum/config")
		return s
	}
	if a, b := sum(), sum("--set", "sessions.api.dedupeWindow=20m"); a == "" || a == b {
		t.Errorf("config checksum didn't change with the config: %q vs %q", a, b)
	}
}

func nestedInt(obj map[string]any, fields ...string) int64 {
	v, _, _ := unstructured.NestedFieldNoCopy(obj, fields...)
	return toInt64(v)
}
