// Package api is the wire contract between kaddie-agent and kaddie-tools:
// HTTP+JSON over TLS on port 8443 (kaddie-tools tab §9.1, §13). The server in
// pkg/tools/server and the client in pkg/agent/tools both use these types.
package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
)

// Request headers (§13.1).
const (
	HeaderSession = "Kaddie-Session"
	HeaderRun     = "Kaddie-Run"
	HeaderCatalog = "Kaddie-Catalog"
)

type IDs struct {
	Session string
	Run     string
}

// Paths (§13.2).
const (
	PathCatalog   = "/v1/catalog"
	PathMode      = "/v1/mode"
	PathProposals = "/v1/proposals"
	// PathCallPrefix + wireName + PathCallSuffix calls a tool.
	PathCallPrefix = "/v1/tools/"
	PathCallSuffix = ":call"
)

// MaxRequestBytes caps a request body (§13.1): it fits the largest proposal.
const MaxRequestBytes = 512 << 10

const (
	KindBuiltin  = "builtin"
	KindExternal = "external"
)

// ToolDef is one tool in the catalog (§9.1). Source is empty for built-ins.
type ToolDef struct {
	WireName    string          `json:"wireName"`
	DisplayName string          `json:"displayName"`
	Source      string          `json:"source"`
	Kind        string          `json:"kind"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Unavailable is a configured source or tool that isn't served (§14.2).
type Unavailable struct {
	Source string `json:"source"`
	Tool   string `json:"tool,omitempty"`
	Reason string `json:"reason"`
}

// Catalog is GET /v1/catalog. CatalogHash is sha256 over the canonical JSON of
// Tools, as "sha256:<hex>".
type Catalog struct {
	CatalogHash string        `json:"catalogHash"`
	Tools       []ToolDef     `json:"tools"`
	Unavailable []Unavailable `json:"unavailable"`
}

type CallRequest struct {
	Arguments json.RawMessage `json:"arguments"`
}

// Attribution says what a call read (§11): it feeds the tool_call record and
// the session visibility check.
type Attribution struct {
	Namespaces  []string            `json:"namespaces"`
	ClusterWide bool                `json:"clusterWide"`
	Objects     []session.ObjectRef `json:"objects"`
}

// CallResult is a successful call (§10.4, §13.2). Content is redacted for
// cluster reads and at most maxResultBytes, truncation marker included.
type CallResult struct {
	Source       string `json:"source"`
	Tool         string `json:"tool"`
	ContentType  string `json:"contentType"`
	Truncated    bool   `json:"truncated"`
	OmittedBytes int    `json:"omittedBytes"`
	Content      string `json:"content"`
	Attribution
}

// ContentTypeProposalCreated is the ContentType of a CallResult whose Content
// is a ProposalCreated: a proposal tool's successful create.
const ContentTypeProposalCreated = "application/vnd.kaddie.proposal-created+json"

// ProposalCreated is what a proposal tool returns once the API server accepted
// the SREProposal. The agent stores it as the proposal_created record (harness
// §4.4) and counts it against the run's caps. Message is the text for the
// model: a human now reviews the proposal.
type ProposalCreated struct {
	Name     string              `json:"name"`
	UID      string              `json:"uid"`
	Spec     json.RawMessage     `json:"spec"`
	Evidence []session.ObjectRef `json:"evidence"`
	Message  string              `json:"message"`
	// HighRiskReason is the first finding's code when the proposal was
	// created flagged high risk; empty otherwise.
	HighRiskReason string `json:"highRiskReason,omitempty"`
}

// Mode is GET /v1/mode: the harness's check before every LLM call.
type Mode struct {
	Mode       string    `json:"mode"`
	ObservedAt time.Time `json:"observedAt"`
}

// ProposalView is one proposal of a session or run, for the session header and
// run reconciliation (harness §4.6.1, §4.7.2). Spec and Status are the
// object's, redacted like any read.
type ProposalView struct {
	Name              string          `json:"name"`
	UID               string          `json:"uid"`
	CreationTimestamp time.Time       `json:"creationTimestamp"`
	Spec              json.RawMessage `json:"spec"`
	Status            json.RawMessage `json:"status,omitempty"`
}

// Proposals is GET /v1/proposals?session=… or ?run=….
type Proposals struct {
	Items []ProposalView `json:"items"`
}

// Error reasons (§13.3). Each is a metric label value.
const (
	ReasonMissingIDs              = "MissingIds"
	ReasonInvalidArguments        = "InvalidArguments"
	ReasonInvalidQuery            = "InvalidQuery"
	ReasonRangeTooLarge           = "RangeTooLarge"
	ReasonTooManyPoints           = "TooManyPoints"
	ReasonUnauthenticated         = "Unauthenticated"
	ReasonForbidden               = "Forbidden"
	ReasonUnknownTool             = "UnknownTool"
	ReasonCatalogChanged          = "CatalogChanged"
	ReasonDuplicate               = "Duplicate"
	ReasonRiskExplanationRequired = "RiskExplanationRequired"
	ReasonAPIProposalsDisabled    = "ApiProposalsDisabled"
	ReasonRepositoryNotRegistered = "RepositoryNotRegistered"
	ReasonProtectedPath           = "ProtectedPath"
	ReasonReadAlreadyGranted      = "ReadAlreadyGranted"
	ReasonEditsDontApply          = "EditsDontApply"
	// ReasonRejected is an API-server rejection of a proposal create (base
	// §6.1), returned to the model at once (base §10.2).
	ReasonRejected          = "Rejected"
	ReasonRateLimited       = "RateLimited"
	ReasonRedactionFailed   = "RedactionFailed"
	ReasonInternal          = "Internal"
	ReasonHalted            = "Halted"
	ReasonSourceUnavailable = "SourceUnavailable"
	ReasonTimeout           = "Timeout"
	ReasonNotFound          = "NotFound"
)

// Error is every error body: {"error": {...}}. Message never holds a
// credential, and cluster data it echoes is redacted first.
type Error struct {
	Reason    string         `json:"reason"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details,omitempty"`
	// Resource names the type a Forbidden read targeted, for
	// kaddie_agent_reads_forbidden_total. It never reaches the wire.
	Resource string `json:"-"`
}

type ErrorBody struct {
	Error Error `json:"error"`
}

func (e *Error) Error() string { return e.Reason + ": " + e.Message }

type statusRule struct {
	status    int
	retryable bool
}

var statusTable = map[string]statusRule{
	ReasonMissingIDs:              {http.StatusBadRequest, false},
	ReasonInvalidArguments:        {http.StatusBadRequest, false},
	ReasonInvalidQuery:            {http.StatusBadRequest, false},
	ReasonRangeTooLarge:           {http.StatusBadRequest, false},
	ReasonTooManyPoints:           {http.StatusBadRequest, false},
	ReasonUnauthenticated:         {http.StatusUnauthorized, false},
	ReasonForbidden:               {http.StatusForbidden, false},
	ReasonUnknownTool:             {http.StatusNotFound, false},
	ReasonNotFound:                {http.StatusNotFound, false},
	ReasonCatalogChanged:          {http.StatusConflict, false},
	ReasonDuplicate:               {http.StatusUnprocessableEntity, false},
	ReasonRiskExplanationRequired: {http.StatusUnprocessableEntity, false},
	ReasonAPIProposalsDisabled:    {http.StatusUnprocessableEntity, false},
	ReasonRepositoryNotRegistered: {http.StatusUnprocessableEntity, false},
	ReasonProtectedPath:           {http.StatusUnprocessableEntity, false},
	ReasonReadAlreadyGranted:      {http.StatusUnprocessableEntity, false},
	ReasonEditsDontApply:          {http.StatusUnprocessableEntity, false},
	ReasonRejected:                {http.StatusUnprocessableEntity, false},
	ReasonRateLimited:             {http.StatusTooManyRequests, true},
	ReasonRedactionFailed:         {http.StatusInternalServerError, false},
	ReasonInternal:                {http.StatusInternalServerError, false},
	ReasonHalted:                  {http.StatusServiceUnavailable, false},
	ReasonSourceUnavailable:       {http.StatusServiceUnavailable, true},
	ReasonTimeout:                 {http.StatusGatewayTimeout, true},
}

// Status returns the HTTP status and retryability of a reason. An unknown
// reason is Internal.
func Status(reason string) (status int, retryable bool) {
	r, ok := statusTable[reason]
	if !ok {
		r = statusTable[ReasonInternal]
	}
	return r.status, r.retryable
}

func NewError(reason, message string) *Error {
	_, retryable := Status(reason)
	return &Error{Reason: reason, Message: message, Retryable: retryable}
}
