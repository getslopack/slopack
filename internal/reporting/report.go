package reporting

import (
	"errors"
	"slices"

	"github.com/getslopack/slopack/internal/domain"
)

// SchemaVersion is the version of the JSON report; see docs/compatibility.md.
const SchemaVersion = 1

type Status string

const (
	StatusPassed  Status = "passed"
	StatusPartial Status = "partial"
	StatusBlocked Status = "blocked"
	StatusFailed  Status = "failed"
)

// ItemStatus is the result of one resource, check, or cleanup.
type ItemStatus string

const (
	ItemPassed        ItemStatus = "passed"
	ItemFailed        ItemStatus = "failed"
	ItemBlocked       ItemStatus = "blocked"
	ItemNotVerified   ItemStatus = "not_verified"
	ItemNotApplicable ItemStatus = "not_applicable"
	// ItemPlanned and ItemSkipped are what inspect expects a snapshot to do.
	ItemPlanned ItemStatus = "planned"
	ItemSkipped ItemStatus = "skipped"
)

// Level is a verification level. Each level includes the ones before it.
type Level string

const (
	LevelIntegrity    Level = "integrity"
	LevelCompleteness Level = "completeness"
	LevelBoot         Level = "boot"
	LevelApplication  Level = "application"
)

func (l Level) rank() int {
	switch l {
	case LevelIntegrity:
		return 1
	case LevelCompleteness:
		return 2
	case LevelBoot:
		return 3
	case LevelApplication:
		return 4
	}
	return 0
}

type Issue struct {
	Code     domain.Code       `json:"code"`
	Severity Severity          `json:"severity"`
	Resource domain.ResourceID `json:"resource,omitempty"`
	Message  string            `json:"message"`
	// ConfigFragment is .slopack.yaml that resolves the issue.
	ConfigFragment string `json:"config_fragment,omitempty"`
	exit           int
}

type ResourceResult struct {
	ID        domain.ResourceID `json:"id"`
	Status    ItemStatus        `json:"status"`
	Kind      domain.Kind       `json:"kind,omitempty"`
	Adapter   string            `json:"adapter,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	CaptureMS int64             `json:"capture_ms,omitempty"`
}

type CheckResult struct {
	ID     string     `json:"id"`
	Status ItemStatus `json:"status"`
}

type ManualAction struct {
	Resource domain.ResourceID `json:"resource,omitempty"`
	Code     domain.Code       `json:"code,omitempty"`
	Message  string            `json:"message"`
	// ConfigFragment is .slopack.yaml that resolves the issue.
	ConfigFragment string `json:"config_fragment,omitempty"`
}

type Checkpoint struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	CreatedAt   string `json:"created_at"`
	SizeBytes   int64  `json:"size_bytes"`
	Consistency string `json:"consistency"`
	Status      Status `json:"status"`
	Pinned      bool   `json:"pinned"`
}

// Report is the result of one command. Fields are added compatibly; text
// output is for people and is not an API.
type Report struct {
	SchemaVersion  int                `json:"schema_version"`
	OperationID    string             `json:"operation_id"`
	Command        string             `json:"command"`
	Status         Status             `json:"status"`
	Project        string             `json:"project,omitempty"`
	PlanID         string             `json:"plan_id,omitempty"`
	SnapshotID     string             `json:"snapshot_id,omitempty"`
	Checkpoints    []Checkpoint       `json:"checkpoints,omitempty"`
	Prune          *PruneResult       `json:"prune,omitempty"`
	RequestedLevel Level              `json:"requested_level,omitempty"`
	AchievedLevel  Level              `json:"achieved_level,omitempty"`
	Signature      *Signature         `json:"signature,omitempty"`
	FileSignature  *Signature         `json:"file_signature,omitempty"`
	Attestations   []Attestation      `json:"attestations,omitempty"`
	Resources      []ResourceResult   `json:"resources"`
	FileChecks     []domain.FileCheck `json:"file_checks,omitempty"`
	Checks         []CheckResult      `json:"checks"`
	// Commands are what the plan runs from the archive on this machine.
	Commands []string `json:"commands,omitempty"`
	// ContextFiles are the files and directories a snapshot keeps that say
	// what the project is for, such as PROJECT.md and AGENTS.md.
	ContextFiles []string `json:"context_files,omitempty"`
	// Archive is the archive snapshot wrote.
	Archive string `json:"archive,omitempty"`
	// KeyFile and Recipient are the user's key and its public key, for key.
	KeyFile   string `json:"key_file,omitempty"`
	Recipient string `json:"recipient,omitempty"`
	// Next is the command to run next, such as snapshot after inspect.
	Next string `json:"next,omitempty"`
	// Files are the files extract wrote, relative to its target.
	Files         []string       `json:"files,omitempty"`
	Errors        []Issue        `json:"errors"`
	Warnings      []Issue        `json:"warnings"`
	Blockers      []Issue        `json:"blockers"`
	ManualActions []ManualAction `json:"manual_actions"`
	Cleanup       ItemStatus     `json:"cleanup"`
	DurationMS    int64          `json:"duration_ms"`
}

type PruneResult struct {
	DryRun bool   `json:"dry_run"`
	Bytes  int64  `json:"archive_bytes"`
	KeptID string `json:"kept_id,omitempty"`
}

// Signature is who signed the archive: status is signed, unknown_signer,
// unsigned, or invalid. Principals name a trusted signer.
type Signature struct {
	Status      string `json:"status"`
	Principals  string `json:"principals,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// AttestationMismatch is the status of an attestation of another archive.
const AttestationMismatch = "mismatch"

// Attestation is a signed statement that the archive was checked: status
// is the trust of its signer as for Signature, or mismatch. New marks the
// one this command wrote.
type Attestation struct {
	Status      string `json:"status"`
	Level       string `json:"level,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
	Principals  string `json:"principals,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	New         bool   `json:"new,omitempty"`
}

// Merge adds the report of a check run after this command, such as the
// verify of snapshot --verify, keeping this report's command and ids.
func (r *Report) Merge(o *Report) {
	r.RequestedLevel, r.AchievedLevel = o.RequestedLevel, o.AchievedLevel
	r.FileSignature, r.Attestations = o.FileSignature, o.Attestations
	if o.Signature != nil {
		r.Signature = o.Signature
	}
	r.Checks = append(r.Checks, o.Checks...)
	r.FileChecks = append(r.FileChecks, o.FileChecks...)
	r.Errors = append(r.Errors, o.Errors...)
	r.Warnings = append(r.Warnings, o.Warnings...)
	r.Blockers = append(r.Blockers, o.Blockers...)
	for _, a := range o.ManualActions {
		if !slices.ContainsFunc(r.ManualActions, func(b ManualAction) bool {
			return a.Code == b.Code && a.Resource == b.Resource && a.Message == b.Message
		}) {
			r.ManualActions = append(r.ManualActions, a)
		}
	}
	if o.Cleanup == ItemFailed {
		r.Cleanup = ItemFailed
	}
}

func New(operationID, command string) *Report {
	return &Report{SchemaVersion: SchemaVersion, OperationID: operationID, Command: command}
}

// Add records err with the severity of its code. An error without a code is
// recorded as internal.unexpected.
func (r *Report) Add(err error) {
	is := issue(err)
	switch is.Severity {
	case SeverityBlocker:
		r.Blockers = append(r.Blockers, is)
	case SeverityWarning:
		r.Warnings = append(r.Warnings, is)
	default:
		r.Errors = append(r.Errors, is)
	}
}

// Warn records err as a warning whatever its code, for example a blocker on
// an optional resource that was skipped.
func (r *Report) Warn(err error) {
	is := issue(err)
	is.Severity = SeverityWarning
	r.Warnings = append(r.Warnings, is)
}

func issue(err error) Issue {
	var de *domain.Error
	if !errors.As(err, &de) {
		de = &domain.Error{Code: CodeUnexpected, Message: err.Error()}
	}
	info := lookup(de.Code)
	return Issue{Code: de.Code, Severity: info.severity, Resource: de.Resource, Message: de.Message,
		ConfigFragment: de.ConfigFragment, exit: info.exit}
}

// PartialWarning also works for saved JSON reports, where exit is private.
func PartialWarning(is Issue) bool {
	return lookup(is.Code).exit == ExitPartial
}

// Finalize sets Status from the issues and results and returns the exit code.
// The first rule that applies wins: invalid input, failure, blocked, partial.
func (r *Report) Finalize() int {
	exit := ExitOK
	for _, is := range r.Errors {
		if is.exit == ExitInput {
			exit = ExitInput
			break
		}
		exit = ExitFailed
	}
	switch {
	case exit == ExitInput || exit == ExitFailed:
	case r.anyItem(ItemFailed) || r.Cleanup == ItemFailed:
		exit = ExitFailed
	case len(r.Blockers) > 0:
		exit = ExitBlocked
	case slices.ContainsFunc(r.Warnings, PartialWarning) || r.anyItem(ItemNotVerified, ItemBlocked) || len(r.ManualActions) > 0 ||
		(r.RequestedLevel != "" && r.AchievedLevel.rank() < r.RequestedLevel.rank()):
		exit = ExitPartial
	}
	r.Status = map[int]Status{
		ExitOK: StatusPassed, ExitFailed: StatusFailed, ExitInput: StatusFailed,
		ExitBlocked: StatusBlocked, ExitPartial: StatusPartial,
	}[exit]
	return exit
}

func (r *Report) anyItem(statuses ...ItemStatus) bool {
	for _, s := range statuses {
		for _, res := range r.Resources {
			if res.Status == s {
				return true
			}
		}
		for _, c := range r.Checks {
			if c.Status == s {
				return true
			}
		}
	}
	return false
}
