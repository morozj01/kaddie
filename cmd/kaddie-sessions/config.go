package main

import (
	"fmt"
	"os"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/morozj01/kaddie/pkg/sessions/server"
)

// config is /etc/kaddie-sessions/config.yaml (Session Store §4), rendered by
// the chart from sessions.* values. Unknown keys are refused. Durations stay
// strings here and become time.Duration in resolve, so an error can name the
// key it came from. Sections the v1 process does not read yet (webhooks,
// triggers) are declared so that a file the chart renders is accepted.
type config struct {
	API struct {
		Port         int    `json:"port"`
		ClaimMaxWait string `json:"claimMaxWait"`
		Follow       struct {
			MaxStreamsPerUser int    `json:"maxStreamsPerUser"`
			MaxStreams        int    `json:"maxStreams"`
			BufferRecords     int    `json:"bufferRecords"`
			Keepalive         string `json:"keepalive"`
		} `json:"follow"`
		List struct {
			MaxPageSize                int `json:"maxPageSize"`
			MaxAccessReviewsPerRequest int `json:"maxAccessReviewsPerRequest"`
		} `json:"list"`
		DedupeWindow string `json:"dedupeWindow"`
	} `json:"api"`
	Caches struct {
		TokenReviewTTL  string `json:"tokenReviewTTL"`
		AccessReviewTTL string `json:"accessReviewTTL"`
	} `json:"caches"`
	LeaderElection struct {
		LeaseDuration string `json:"leaseDuration"`
		RenewDeadline string `json:"renewDeadline"`
		RetryPeriod   string `json:"retryPeriod"`
	} `json:"leaderElection"`
	Store struct {
		Driver string `json:"driver"`
		Socket string `json:"socket"`
	} `json:"store"`
	RetentionDays *int `json:"retentionDays"`
	Budgets       struct {
		Run struct {
			MaxAttempts  int `json:"maxAttempts"`
			LeaseSeconds int `json:"leaseSeconds"`
		} `json:"run"`
		Global struct {
			MaxConcurrentRuns int `json:"maxConcurrentRuns"`
			Triggered         struct {
				MaxRunsPerDay int `json:"maxRunsPerDay"`
			} `json:"triggered"`
		} `json:"global"`
	} `json:"budgets"`
	Quotas struct {
		Human struct {
			StartsPerHour int `json:"startsPerHour"`
		} `json:"human"`
	} `json:"quotas"`
	Webhooks struct {
		Enabled            bool     `json:"enabled"`
		Port               int      `json:"port"`
		RateLimitPerMinute int      `json:"rateLimitPerMinute"`
		Secrets            []string `json:"secrets"`
	} `json:"webhooks"`
	Proposals struct {
		ExpirySeconds int `json:"expirySeconds"`
	} `json:"proposals"`
	ProposalRetention struct {
		Interval  string `json:"interval"`
		Retention string `json:"retention"`
	} `json:"proposalRetention"`
	Triggers struct {
		CELCostLimit           int    `json:"celCostLimit"`
		CELTimeout             string `json:"celTimeout"`
		Resync                 string `json:"resync"`
		StatusMinInterval      string `json:"statusMinInterval"`
		MaxInstancesPerTrigger int    `json:"maxInstancesPerTrigger"`
	} `json:"triggers"`
}

// defaultConfig holds the values of Session Store §4 for any key the file
// leaves out.
func defaultConfig() *config {
	var c config
	c.API.Port = 8443
	c.API.ClaimMaxWait = "30s"
	c.API.DedupeWindow = "10m"
	c.API.Follow.MaxStreamsPerUser = 20
	c.API.Follow.MaxStreams = 1000
	c.API.Follow.BufferRecords = 1000
	c.API.Follow.Keepalive = "15s"
	c.API.List.MaxPageSize = 200
	c.API.List.MaxAccessReviewsPerRequest = 200
	c.Caches.TokenReviewTTL = "60s"
	c.Caches.AccessReviewTTL = "60s"
	c.LeaderElection.LeaseDuration = "15s"
	c.LeaderElection.RenewDeadline = "10s"
	c.LeaderElection.RetryPeriod = "2s"
	c.Store.Driver = "filesystem"
	c.Store.Socket = "/var/run/kaddie/store/store.sock"
	c.ProposalRetention.Interval = "15m"
	c.ProposalRetention.Retention = "720h"
	c.Budgets.Run.MaxAttempts = 3
	c.Budgets.Run.LeaseSeconds = 60
	c.Budgets.Global.MaxConcurrentRuns = 4
	c.Budgets.Global.Triggered.MaxRunsPerDay = 200
	c.Quotas.Human.StartsPerHour = 20
	return &c
}

// settings is the validated configuration, in the types the process uses.
type settings struct {
	APIPort int
	// ClaimMaxWait and DedupeWindow bound the long-poll and the retry memory.
	ClaimMaxWait, DedupeWindow, TokenReviewTTL, AccessReviewTTL time.Duration

	LeaseDuration, RenewDeadline, RetryPeriod time.Duration

	StoreSocket string

	MaxAttempts, LeaseSeconds, MaxConcurrentRuns, MaxTriggerRunsPerDay, StartsPerHour int

	// RetentionDays is zero when sessions are kept forever.
	RetentionDays int
	// RetentionInterval and ProposalRetention are proposalRetention.interval
	// and .retention; ProposalExpiry is proposals.expirySeconds, zero for never.
	RetentionInterval, ProposalRetention, ProposalExpiry time.Duration

	// Read is api.follow and api.list; zero fields take the §4 defaults.
	Read server.ReadConfig
}

// configError names the key a value is wrong at.
type configError struct{ key, problem string }

func (e *configError) Error() string { return fmt.Sprintf("config key %s: %s", e.key, e.problem) }

func bad(key, format string, args ...any) error {
	return &configError{key: key, problem: fmt.Sprintf(format, args...)}
}

// loadSettings reads and validates the file at path.
func loadSettings(path string) (*settings, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the --config flag, set by the operator.
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c := defaultConfig()
	if err := yaml.UnmarshalStrict(data, c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return c.resolve()
}

type durationKey struct {
	key string
	val string
	out *time.Duration
}

// resolve checks every value that startup validation covers (Session Store
// §4) and returns the first failure, naming its key:
//
//   - budgets.run.leaseSeconds at least 30, because the agent heartbeats at
//     least every 20 s;
//   - retentionDays, when set, in 1-3650;
//   - leaderElection.renewDeadline below leaseDuration, and retryPeriod x 1.2
//     below renewDeadline (client-go's rule).
//
// The fourth rule of §4, a driver sidecar image without a digest, is
// enforced by the chart (sessions.store.custom.image must name a digest):
// this process cannot see the images of its own pod.
func (c *config) resolve() (*settings, error) {
	var s settings
	for _, d := range []durationKey{
		{"api.claimMaxWait", c.API.ClaimMaxWait, &s.ClaimMaxWait},
		{"api.dedupeWindow", c.API.DedupeWindow, &s.DedupeWindow},
		{"api.follow.keepalive", c.API.Follow.Keepalive, &s.Read.Keepalive},
		{"caches.tokenReviewTTL", c.Caches.TokenReviewTTL, &s.TokenReviewTTL},
		{"caches.accessReviewTTL", c.Caches.AccessReviewTTL, &s.AccessReviewTTL},
		{"proposalRetention.interval", c.ProposalRetention.Interval, &s.RetentionInterval},
		{"proposalRetention.retention", c.ProposalRetention.Retention, &s.ProposalRetention},
		{"leaderElection.leaseDuration", c.LeaderElection.LeaseDuration, &s.LeaseDuration},
		{"leaderElection.renewDeadline", c.LeaderElection.RenewDeadline, &s.RenewDeadline},
		{"leaderElection.retryPeriod", c.LeaderElection.RetryPeriod, &s.RetryPeriod},
	} {
		v, err := time.ParseDuration(d.val)
		if err != nil {
			return nil, bad(d.key, "%q is not a duration such as 30s", d.val)
		}
		if v <= 0 {
			return nil, bad(d.key, "must be positive, got %s", d.val)
		}
		*d.out = v
	}

	switch {
	case c.API.Port < 1 || c.API.Port > 65535:
		return nil, bad("api.port", "must be 1-65535, got %d", c.API.Port)
	case c.Store.Socket == "":
		return nil, bad("store.socket", "must not be empty")
	case c.Budgets.Run.LeaseSeconds < 30:
		return nil, bad("budgets.run.leaseSeconds", "must be at least 30 because the agent heartbeats at least every 20 s, got %d", c.Budgets.Run.LeaseSeconds)
	case c.Budgets.Run.MaxAttempts < 1:
		return nil, bad("budgets.run.maxAttempts", "must be at least 1, got %d", c.Budgets.Run.MaxAttempts)
	case c.Budgets.Global.MaxConcurrentRuns < 1:
		return nil, bad("budgets.global.maxConcurrentRuns", "must be at least 1, got %d", c.Budgets.Global.MaxConcurrentRuns)
	case c.Proposals.ExpirySeconds < 0:
		return nil, bad("proposals.expirySeconds", "must not be negative, got %d", c.Proposals.ExpirySeconds)
	case c.Budgets.Global.Triggered.MaxRunsPerDay < 0:
		return nil, bad("budgets.global.triggered.maxRunsPerDay", "must not be negative, got %d", c.Budgets.Global.Triggered.MaxRunsPerDay)
	}
	if c.RetentionDays != nil {
		if d := *c.RetentionDays; d < 1 || d > 3650 {
			return nil, bad("retentionDays", "must be 1-3650 when set, got %d", d)
		}
		s.RetentionDays = *c.RetentionDays
	}
	if s.RenewDeadline >= s.LeaseDuration {
		return nil, bad("leaderElection.renewDeadline", "%s must be less than leaseDuration %s", s.RenewDeadline, s.LeaseDuration)
	}
	if time.Duration(1.2*float64(s.RetryPeriod)) >= s.RenewDeadline {
		return nil, bad("leaderElection.retryPeriod", "%s x 1.2 must be less than renewDeadline %s", s.RetryPeriod, s.RenewDeadline)
	}

	s.ProposalExpiry = time.Duration(c.Proposals.ExpirySeconds) * time.Second
	s.APIPort = c.API.Port
	s.StoreSocket = c.Store.Socket
	s.MaxAttempts, s.LeaseSeconds = c.Budgets.Run.MaxAttempts, c.Budgets.Run.LeaseSeconds
	s.MaxConcurrentRuns = c.Budgets.Global.MaxConcurrentRuns
	s.MaxTriggerRunsPerDay = c.Budgets.Global.Triggered.MaxRunsPerDay
	if n := c.Quotas.Human.StartsPerHour; n < 0 {
		return nil, bad("quotas.human.startsPerHour", "must not be negative, got %d", n)
	}
	s.StartsPerHour = c.Quotas.Human.StartsPerHour
	for _, n := range []struct {
		key string
		val int
		dst *int
	}{
		{"api.follow.maxStreamsPerUser", c.API.Follow.MaxStreamsPerUser, &s.Read.MaxStreamsPerUser},
		{"api.follow.maxStreams", c.API.Follow.MaxStreams, &s.Read.MaxStreams},
		{"api.follow.bufferRecords", c.API.Follow.BufferRecords, &s.Read.BufferRecords},
		{"api.list.maxPageSize", c.API.List.MaxPageSize, &s.Read.MaxPageSize},
		{"api.list.maxAccessReviewsPerRequest", c.API.List.MaxAccessReviewsPerRequest, &s.Read.MaxAccessReviews},
	} {
		if n.val < 0 {
			return nil, bad(n.key, "must not be negative, got %d", n.val)
		}
		*n.dst = n.val
	}
	return &s, nil
}
