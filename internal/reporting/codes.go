package reporting

import (
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/trust"
)

// CodeUnexpected marks an error that carries no code of its own.
const CodeUnexpected domain.Code = "internal.unexpected"

type Severity string

const (
	SeverityError   Severity = "error"
	SeverityBlocker Severity = "blocker"
	SeverityWarning Severity = "warning"
)

const (
	ExitOK      = 0
	ExitFailed  = 1
	ExitInput   = 2
	ExitBlocked = 3
	ExitPartial = 4
)

type codeInfo struct {
	severity Severity
	exit     int
}

// codes mirrors the tables in docs/error-codes.md; a test keeps them equal.
var codes = map[domain.Code]codeInfo{
	config.CodeInvalid: {SeverityError, ExitInput},

	domain.CodeInvalidResource:   {SeverityError, ExitFailed},
	domain.CodeInvalidPhase:      {SeverityError, ExitFailed},
	domain.CodeDuplicateResource: {SeverityError, ExitFailed},
	domain.CodeMissingDependency: {SeverityError, ExitFailed},
	domain.CodeDependencyCycle:   {SeverityError, ExitFailed},

	registry.CodeInvalidAdapter:   {SeverityError, ExitFailed},
	registry.CodeDuplicateAdapter: {SeverityError, ExitFailed},
	registry.CodeAdapterNotFound:  {SeverityBlocker, ExitBlocked},
	registry.CodeAdapterKind:      {SeverityError, ExitInput},
	registry.CodeAmbiguousAdapter: {SeverityBlocker, ExitBlocked},

	planner.CodeUnsupportedOperation:  {SeverityBlocker, ExitBlocked},
	planner.CodeMissingFeature:        {SeverityBlocker, ExitBlocked},
	planner.CodeDependencyUnavailable: {SeverityBlocker, ExitBlocked},
	planner.CodeApprovalRequired:      {SeverityBlocker, ExitBlocked},
	planner.CodeStale:                 {SeverityBlocker, ExitBlocked},

	journal.CodeLocked:     {SeverityBlocker, ExitBlocked},
	journal.CodeUnfinished: {SeverityBlocker, ExitBlocked},
	journal.CodeCorrupt:    {SeverityError, ExitFailed},

	policy.CodeSecretInArgs: {SeverityError, ExitFailed},

	archive.CodeExists:           {SeverityError, ExitInput},
	archive.CodeInvalidRecipient: {SeverityError, ExitInput},
	archive.CodeDecryptFailed:    {SeverityError, ExitInput},
	archive.CodeCorrupt:          {SeverityError, ExitFailed},
	archive.CodeInvalid:          {SeverityError, ExitFailed},
	archive.CodeLimit:            {SeverityError, ExitFailed},
	archive.CodeNoSpace:          {SeverityError, ExitFailed},

	manifest.CodeInvalid:           {SeverityError, ExitFailed},
	manifest.CodeUnsupportedFormat: {SeverityBlocker, ExitBlocked},

	trust.CodeUnknownSigner:     {SeverityWarning, ExitOK},
	trust.CodeSignatureInvalid:  {SeverityBlocker, ExitBlocked},
	trust.CodeSignatureRequired: {SeverityBlocker, ExitBlocked},
	trust.CodeSignFailed:        {SeverityError, ExitFailed},
	trust.CodeSignersInvalid:    {SeverityError, ExitInput},

	platform.CodeCommandNotFound: {SeverityBlocker, ExitBlocked},
	platform.CodeCommandFailed:   {SeverityError, ExitFailed},
	platform.CodeUnsupportedFile: {SeverityBlocker, ExitBlocked},
	platform.CodeFileChanged:     {SeverityError, ExitFailed},
	platform.CodeFileExists:      {SeverityBlocker, ExitBlocked},
	platform.CodeInvalidTree:     {SeverityError, ExitFailed},

	// Codes of packages that import reporting are literals; their tests
	// check that they are documented.
	"input.usage":                  {SeverityError, ExitInput},
	"checkpoint.protected":         {SeverityBlocker, ExitBlocked},
	"key.created":                  {SeverityWarning, ExitOK},
	"input.unreadable":             {SeverityError, ExitInput},
	"restore.target_not_empty":     {SeverityBlocker, ExitBlocked},
	"verify.unsupported_level":     {SeverityBlocker, ExitBlocked},
	"verify.network_allowed":       {SeverityWarning, ExitOK},
	"verify.no_checks":             {SeverityBlocker, ExitBlocked},
	"verify.check_unsupported":     {SeverityBlocker, ExitBlocked},
	"verify.check_failed":          {SeverityError, ExitFailed},
	"snapshot.check_dropped":       {SeverityWarning, ExitOK},
	"snapshot.no_context":          {SeverityWarning, ExitOK},
	"extract.not_found":            {SeverityWarning, ExitOK},
	"trust.attestation_mismatch":   {SeverityWarning, ExitOK},
	"trust.attestation_invalid":    {SeverityWarning, ExitOK},
	"trust.attest_failed":          {SeverityError, ExitFailed},
	"restore.unsupported_payload":  {SeverityBlocker, ExitBlocked},
	"snapshot.modes_derived":       {SeverityWarning, ExitOK},
	"snapshot.platform_bound":      {SeverityWarning, ExitOK},
	"snapshot.platform_excluded":   {SeverityError, ExitInput},
	"snapshot.not_portable":        {SeverityBlocker, ExitBlocked},
	"snapshot.quiesce_unavailable": {SeverityBlocker, ExitBlocked},
	"snapshot.unknown_writers":     {SeverityWarning, ExitOK},
	"snapshot.resume_failed":       {SeverityWarning, ExitPartial},
	"restore.platform_unsupported": {SeverityBlocker, ExitBlocked},

	// Adapter codes are literals: the core must not import adapters. Each
	// adapter's tests check that its codes are documented.
	"compose.ambiguous_files":      {SeverityBlocker, ExitBlocked},
	"compose.database_bind_mount":  {SeverityWarning, ExitOK},
	"compose.database_volume":      {SeverityWarning, ExitOK},
	"compose.image_conflict":       {SeverityBlocker, ExitBlocked},
	"compose.image_differs":        {SeverityWarning, ExitOK},
	"compose.image_loaded":         {SeverityWarning, ExitOK},
	"compose.image_missing":        {SeverityBlocker, ExitBlocked},
	"compose.image_platform":       {SeverityBlocker, ExitBlocked},
	"compose.image_unpinned":       {SeverityWarning, ExitOK},
	"compose.invalid_argument":     {SeverityError, ExitInput},
	"compose.project_exists":       {SeverityBlocker, ExitBlocked},
	"compose.resource_conflict":    {SeverityBlocker, ExitBlocked},
	"compose.sandbox_refused":      {SeverityBlocker, ExitBlocked},
	"compose.not_isolated":         {SeverityError, ExitFailed},
	"compose.not_captured":         {SeverityWarning, ExitPartial},
	"compose.outside_project":      {SeverityBlocker, ExitBlocked},
	"compose.stack_mismatch":       {SeverityWarning, ExitOK},
	"compose.start_command":        {SeverityWarning, ExitOK},
	"compose.unsupported_database": {SeverityWarning, ExitPartial},
	"compose.external_database":    {SeverityWarning, ExitPartial},
	"compose.rebuildable_cache":    {SeverityWarning, ExitOK},
	"compose.undeclared_database":  {SeverityWarning, ExitPartial},
	"compose.unsafe":               {SeverityWarning, ExitOK},
	"compose.unsupported_key":      {SeverityBlocker, ExitBlocked},

	"source.invalid_argument":    {SeverityError, ExitInput},
	"source.excluded_by_default": {SeverityWarning, ExitOK},
	"restore.files_mismatch":     {SeverityError, ExitFailed},
	"verify.no_file_inventory":   {SeverityWarning, ExitOK},
	"source.required_missing":    {SeverityBlocker, ExitBlocked},
	"source.required_excluded":   {SeverityBlocker, ExitBlocked},
	"source.nested_git":          {SeverityWarning, ExitPartial},
	"source.changed_while_read":  {SeverityWarning, ExitPartial},

	"git.invalid_argument":  {SeverityError, ExitInput},
	"git.not_installed":     {SeverityWarning, ExitPartial},
	"git.not_root":          {SeverityWarning, ExitOK},
	"git.remote_dropped":    {SeverityWarning, ExitOK},
	"git.unsupported_state": {SeverityBlocker, ExitBlocked},

	"secrets.external_database": {SeverityWarning, ExitPartial},
	"secrets.invalid_argument":  {SeverityError, ExitInput},
	"secrets.missing_file":      {SeverityBlocker, ExitBlocked},

	"mysql.invalid_argument":  {SeverityError, ExitInput},
	"mysql.command_failed":    {SeverityError, ExitFailed},
	"mysql.invalid_dump":      {SeverityError, ExitFailed},
	"mysql.incompatible":      {SeverityBlocker, ExitBlocked},
	"mysql.non_transactional": {SeverityBlocker, ExitBlocked},
	"mysql.target_not_empty":  {SeverityBlocker, ExitBlocked},
	"mysql.account_skipped":   {SeverityWarning, ExitPartial},
	"mysql.password_missing":  {SeverityBlocker, ExitBlocked},
	"mysql.catalog_changed":   {SeverityError, ExitFailed},

	"postgresql.invalid_argument":      {SeverityError, ExitInput},
	"postgresql.dump_unreadable":       {SeverityError, ExitFailed},
	"postgresql.target_not_empty":      {SeverityBlocker, ExitBlocked},
	"postgresql.incompatible":          {SeverityBlocker, ExitBlocked},
	"postgresql.unsupported_role":      {SeverityBlocker, ExitBlocked},
	"postgresql.password_missing":      {SeverityBlocker, ExitBlocked},
	"postgresql.password_not_captured": {SeverityWarning, ExitPartial},
	"postgresql.database_excluded":     {SeverityWarning, ExitOK},
	"postgresql.database_skipped":      {SeverityWarning, ExitPartial},

	"recipe.invalid":              {SeverityError, ExitInput},
	"recipe.unsupported_version":  {SeverityError, ExitInput},
	"recipe.invalid_argument":     {SeverityError, ExitInput},
	"recipe.unknown":              {SeverityError, ExitInput},
	"recipe.undetected":           {SeverityError, ExitInput},
	"recipe.ambiguous":            {SeverityBlocker, ExitBlocked},
	"recipe.no_lockfile":          {SeverityWarning, ExitOK},
	"recipe.unpinned_version":     {SeverityWarning, ExitOK},
	"recipe.toolchain_missing":    {SeverityWarning, ExitOK},
	"recipe.no_start":             {SeverityWarning, ExitOK},
	"recipe.offline_unsupported":  {SeverityBlocker, ExitBlocked},
	"recipe.mise_missing":         {SeverityBlocker, ExitBlocked},
	"recipe.other_platform":       {SeverityBlocker, ExitBlocked},
	"recipe.not_isolated":         {SeverityWarning, ExitOK},
	"recipe.sandbox_unavailable":  {SeverityBlocker, ExitBlocked},
	"recipe.sandbox_not_isolated": {SeverityError, ExitFailed},
	"recipe.port_in_use":          {SeverityBlocker, ExitBlocked},
	"recipe.not_healthy":          {SeverityError, ExitFailed},

	"sqlite.invalid_argument": {SeverityError, ExitInput},
	"sqlite.missing":          {SeverityError, ExitInput},
	"sqlite.corrupt":          {SeverityError, ExitFailed},
	"sqlite.undeclared":       {SeverityWarning, ExitPartial},

	"volume.changed_while_read": {SeverityWarning, ExitPartial},
	"volume.exists":             {SeverityBlocker, ExitBlocked},
	"volume.invalid_argument":   {SeverityError, ExitInput},
	"volume.invalid_stream":     {SeverityError, ExitFailed},
	"volume.missing":            {SeverityBlocker, ExitBlocked},
	"volume.setid_removed":      {SeverityWarning, ExitOK},
	"volume.special_files":      {SeverityWarning, ExitOK},

	"kvdir.invalid_argument": {SeverityError, ExitInput},
	"kvdir.target_not_empty": {SeverityBlocker, ExitBlocked},

	CodeUnexpected: {SeverityError, ExitFailed},
}

func lookup(c domain.Code) codeInfo {
	if info, ok := codes[c]; ok {
		return info
	}
	return codes[CodeUnexpected]
}
