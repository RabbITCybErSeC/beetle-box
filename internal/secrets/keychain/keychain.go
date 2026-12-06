package keychain

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

const (
	defaultSecurityBinary = "/usr/bin/security"
	servicePrefix         = "beetle-box.sandbox."
	namedService          = "beetle-box.credential"

	exitKeychainLocked         = 36
	exitKeychainItemNotFound   = 44
	exitKeychainNotFound       = 51
	exitKeychainBinaryNotFound = 127
)

var (
	_ secrets.Store = (*Store)(nil)

	sandboxIDPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	scopedIdentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

type commandRunner interface {
	run(ctx context.Context, name string, args []string, stdin string) (commandResult, error)
}

type commandResult struct {
	stdout   string
	stderr   string
	exitCode int
}

// Option configures a Store.
type Option func(*Store)

// Store implements secrets.Store against the macOS Keychain via /usr/bin/security.
type Store struct {
	runner            commandRunner
	osName            string
	securityPath      string
	clock             func() time.Time
	credentialService string
}

type execRunner struct{}

type keychainMetadata struct {
	Scope     string `json:"scope,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// NewStore creates a fail-closed macOS Keychain Store.
func NewStore(options ...Option) *Store {
	store := &Store{
		runner:            execRunner{},
		osName:            runtime.GOOS,
		securityPath:      defaultSecurityBinary,
		clock:             func() time.Time { return time.Now().UTC() },
		credentialService: namedService,
	}
	for _, option := range options {
		if option != nil {
			option(store)
		}
	}
	return store
}

func withRunner(runner commandRunner) Option {
	return func(store *Store) {
		if runner != nil {
			store.runner = runner
		}
	}
}

func withOS(osName string) Option {
	return func(store *Store) {
		store.osName = osName
	}
}

func withClock(clock func() time.Time) Option {
	return func(store *Store) {
		if clock != nil {
			store.clock = clock
		}
	}
}

func (execRunner) run(ctx context.Context, name string, args []string, stdin string) (commandResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	result := commandResult{
		stdout: stdout.String(),
		stderr: stderr.String(),
	}
	if err == nil {
		return result, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.exitCode = exitErr.ExitCode()
		return result, nil
	}
	return result, err
}

func (store *Store) Health(ctx context.Context, _ bool) error {
	if err := store.preflight(ctx); err != nil {
		return err
	}
	result, err := store.runner.run(ctx, store.securityPath, []string{"show-keychain-info"}, "")
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil || result.exitCode != 0 {
		return classifyCommandError("check keychain health", result, err)
	}
	return nil
}

func (store *Store) Set(ctx context.Context, ref secrets.SecretRef, value domain.SecretValue) error {
	if err := store.preflight(ctx); err != nil {
		return err
	}
	if err := validateRef(ref); err != nil {
		return err
	}
	if value.IsEmpty() {
		return &domain.AppError{
			Code:     "INVALID_SECRET_VALUE",
			Message:  "secret value must not be empty",
			ExitCode: domain.ExitUsage,
		}
	}
	if ref.SandboxID == "" {
		return store.setNamedCredential(ctx, ref, value)
	}

	service := serviceName(ref.SandboxID)
	account := accountName(ref)
	now := store.clock().UTC()
	createdAt, err := store.lookupCreatedAt(ctx, service, account, now)
	if err != nil {
		return err
	}

	metaBytes, err := json.Marshal(keychainMetadata{
		Scope:     ref.Scope,
		CreatedAt: createdAt.Format(time.RFC3339Nano),
		UpdatedAt: now.Format(time.RFC3339Nano),
	})
	if err != nil {
		return fmt.Errorf("marshal keychain metadata: %w", err)
	}

	// Pass secret material exclusively via hex-encoded stdin (-X) so argv never contains credentials.
	hexSecret := hex.EncodeToString([]byte(value.Expose()))
	stdin := fmt.Sprintf("add-generic-password -U -a %s -s %s -j '%s' -X %s\n", account, service, string(metaBytes), hexSecret)
	result, runErr := store.runner.run(ctx, store.securityPath, []string{"-i"}, stdin)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if runErr != nil || result.exitCode != 0 {
		return classifyCommandError("store secret", result, runErr)
	}
	return nil
}

func (store *Store) Get(ctx context.Context, ref secrets.SecretRef) (domain.SecretValue, error) {
	if err := store.preflight(ctx); err != nil {
		return domain.SecretValue{}, err
	}
	if err := validateRef(ref); err != nil {
		return domain.SecretValue{}, err
	}
	if ref.SandboxID == "" {
		return store.readNamedCredential(ctx, ref)
	}

	result, err := store.runner.run(
		ctx,
		store.securityPath,
		[]string{"find-generic-password", "-s", serviceName(ref.SandboxID), "-a", accountName(ref), "-g"},
		"",
	)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return domain.SecretValue{}, ctxErr
	}
	if err != nil || result.exitCode != 0 {
		if result.exitCode == exitKeychainItemNotFound || isNotFoundMessage(result.stderr) {
			return domain.SecretValue{}, &domain.AppError{
				Code:     "SECRET_NOT_FOUND",
				Message:  fmt.Sprintf("secret %q not found for sandbox %q", ref.Name, ref.SandboxID),
				ExitCode: domain.ExitError,
			}
		}
		return domain.SecretValue{}, classifyCommandError("read secret", result, err)
	}

	raw, ok := parsePasswordOutput(result.stderr, result.stdout)
	if !ok {
		return domain.SecretValue{}, &domain.AppError{
			Code:     "KEYCHAIN_ERROR",
			Message:  "keychain command failed during read secret: missing password output",
			ExitCode: domain.ExitError,
		}
	}
	return domain.NewSecret(raw), nil
}

func (store *Store) Delete(ctx context.Context, ref secrets.SecretRef) error {
	if err := store.preflight(ctx); err != nil {
		return err
	}
	if err := validateRef(ref); err != nil {
		return err
	}
	if ref.SandboxID == "" {
		return store.deleteNamedCredential(ctx, ref)
	}

	result, err := store.runner.run(
		ctx,
		store.securityPath,
		[]string{"delete-generic-password", "-s", serviceName(ref.SandboxID), "-a", accountName(ref)},
		"",
	)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil || result.exitCode != 0 {
		if result.exitCode == exitKeychainItemNotFound || isNotFoundMessage(result.stderr) {
			return nil
		}
		return classifyCommandError("delete secret", result, err)
	}
	return nil
}

func (store *Store) DeleteBySandbox(ctx context.Context, sandboxID string) error {
	if err := store.preflight(ctx); err != nil {
		return err
	}
	if !sandboxIDPattern.MatchString(sandboxID) {
		return invalidRefError("invalid sandbox ID")
	}

	items, err := store.List(ctx, sandboxID)
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := store.Delete(ctx, item.Ref); err != nil {
			return err
		}
	}
	return nil
}

func (store *Store) List(ctx context.Context, sandboxID string) ([]secrets.SecretMeta, error) {
	if err := store.preflight(ctx); err != nil {
		return nil, err
	}
	if sandboxID == secrets.NamedCredentialList {
		return store.listNamedCredentials(ctx)
	}
	if sandboxID != "" && !sandboxIDPattern.MatchString(sandboxID) {
		return nil, invalidRefError("invalid sandbox ID")
	}

	// Never pass -d to dump-keychain so secret values are never decrypted or read.
	result, err := store.runner.run(ctx, store.securityPath, []string{"dump-keychain"}, "")
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil || result.exitCode != 0 {
		return nil, classifyCommandError("list secrets", result, err)
	}

	items := parseDumpKeychain(result.stdout, sandboxID)
	slices.SortFunc(items, compareSecretMeta)
	return items, nil
}

func (store *Store) preflight(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if store.osName != "darwin" {
		return &domain.AppError{
			Code:     "KEYCHAIN_UNSUPPORTED",
			Message:  fmt.Sprintf("macOS Keychain is unsupported on %s", store.osName),
			NextStep: "run Beetle Box on macOS with an unlocked login Keychain",
			ExitCode: domain.ExitPrerequisiteError,
		}
	}
	return nil
}

func (store *Store) lookupCreatedAt(ctx context.Context, service, account string, fallback time.Time) (time.Time, error) {
	result, err := store.runner.run(
		ctx,
		store.securityPath,
		[]string{"find-generic-password", "-s", service, "-a", account},
		"",
	)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return time.Time{}, ctxErr
	}
	if err != nil || result.exitCode != 0 {
		if result.exitCode == exitKeychainItemNotFound || isNotFoundMessage(result.stderr) {
			return fallback, nil
		}
		if isLockedResult(result) || isUnavailableResult(result, err) {
			return time.Time{}, classifyCommandError("lookup secret metadata", result, err)
		}
		return fallback, nil
	}

	for _, line := range strings.Split(result.stdout, "\n") {
		key, val, ok := parseAttributeLine(line)
		if ok && key == "icmt" {
			meta := parseMetadataComment(val)
			if !meta.CreatedAt.IsZero() {
				return meta.CreatedAt, nil
			}
		}
	}
	return fallback, nil
}

func validateRef(ref secrets.SecretRef) error {
	if !sandboxIDPattern.MatchString(ref.SandboxID) && !(ref.SandboxID == "" && ref.Scope == secrets.CredentialScope) {
		return invalidRefError("invalid sandbox ID")
	}
	if !scopedIdentPattern.MatchString(ref.Name) {
		return invalidRefError("invalid secret name")
	}
	if ref.Scope != "" && !scopedIdentPattern.MatchString(ref.Scope) {
		return invalidRefError("invalid secret scope")
	}
	return nil
}

func invalidRefError(message string) error {
	return &domain.AppError{
		Code:     "INVALID_SECRET_REF",
		Message:  message,
		ExitCode: domain.ExitUsage,
	}
}

func unavailableNamedKeychain(message string) error {
	return &domain.AppError{Code: "KEYCHAIN_UNAVAILABLE", Message: message, ExitCode: domain.ExitPrerequisiteError}
}

func serviceName(sandboxID string) string {
	return servicePrefix + sandboxID
}

func accountName(ref secrets.SecretRef) string {
	if ref.Scope == "" {
		return ref.Name
	}
	return ref.Scope + "/" + ref.Name
}

// classifyCommandError maps /usr/bin/security failures to sanitized domain errors
// without forwarding raw stderr, preventing accidental leakage of echoed secrets.
func classifyCommandError(operation string, result commandResult, runErr error) error {
	if isLockedResult(result) {
		return &domain.AppError{
			Code:     "KEYCHAIN_LOCKED",
			Message:  fmt.Sprintf("macOS Keychain is locked during %s", operation),
			NextStep: "unlock the macOS login Keychain before retrying",
			ExitCode: domain.ExitPrerequisiteError,
		}
	}
	if isUnavailableResult(result, runErr) {
		return &domain.AppError{
			Code:     "KEYCHAIN_UNAVAILABLE",
			Message:  fmt.Sprintf("macOS Keychain is unavailable during %s", operation),
			NextStep: "ensure /usr/bin/security is installed and a login Keychain exists",
			ExitCode: domain.ExitPrerequisiteError,
		}
	}
	return &domain.AppError{
		Code:     "KEYCHAIN_ERROR",
		Message:  fmt.Sprintf("keychain command failed during %s (exit %d)", operation, result.exitCode),
		ExitCode: domain.ExitError,
	}
}

func isLockedResult(result commandResult) bool {
	if result.exitCode == exitKeychainLocked {
		return true
	}
	lower := strings.ToLower(result.stderr)
	return strings.Contains(lower, "errsecinteractionnotallowed") ||
		strings.Contains(lower, "user interaction is not allowed") ||
		strings.Contains(lower, "keychain is locked")
}

func isUnavailableResult(result commandResult, runErr error) bool {
	if runErr != nil || result.exitCode == exitKeychainNotFound || result.exitCode == exitKeychainBinaryNotFound {
		return true
	}
	lower := strings.ToLower(result.stderr)
	return strings.Contains(lower, "a keychain could not be found") ||
		strings.Contains(lower, "no such keychain")
}

func isNotFoundMessage(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "errsecitemnotfound") ||
		strings.Contains(lower, "could not be found in the keychain")
}

// parsePasswordOutput extracts the credential from `security find-generic-password -g`,
// which emits `password: "<quoted>"` for printable ASCII and `password: 0x<hex>  "<preview>"`
// for non-printable/multiline/binary secrets (on stderr, or stdout in mocks).
func parsePasswordOutput(stderr, stdout string) (string, bool) {
	for _, stream := range []string{stderr, stdout} {
		for _, rawLine := range strings.Split(stream, "\n") {
			line := strings.TrimLeft(strings.TrimSuffix(rawLine, "\r"), " \t")
			rest, ok := strings.CutPrefix(line, "password:")
			if !ok {
				continue
			}
			value := strings.TrimLeft(rest, " \t")
			if strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) && len(value) >= 2 {
				return unescapeKeychainQuoted(value[1 : len(value)-1]), true
			}
			if hexPart, hasHex := strings.CutPrefix(value, "0x"); hasHex {
				return decodeHexToken(hexPart)
			}
			if hexPart, hasHex := strings.CutPrefix(value, "0X"); hasHex {
				return decodeHexToken(hexPart)
			}
		}
	}
	return "", false
}

func decodeHexToken(hexPart string) (string, bool) {
	fields := strings.Fields(hexPart)
	if len(fields) == 0 {
		return "", false
	}
	decoded, ok := tryDecodeHex(fields[0])
	if !ok {
		return "", false
	}
	return string(decoded), true
}

func unescapeKeychainQuoted(raw string) string {
	var out strings.Builder
	out.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) && (raw[i+1] == '"' || raw[i+1] == '\\') {
			i++
		}
		out.WriteByte(raw[i])
	}
	return out.String()
}

func tryDecodeHex(value string) ([]byte, bool) {
	if len(value) == 0 || len(value)%2 != 0 {
		return nil, false
	}
	decoded, err := hex.DecodeString(value)
	if err != nil {
		return nil, false
	}
	return decoded, true
}

func parseDumpKeychain(output, filterSandboxID string) []secrets.SecretMeta {
	type rawItem struct {
		class   string
		service string
		account string
		comment string
	}

	var items []secrets.SecretMeta
	var current rawItem
	inItem := false

	flush := func() {
		if !inItem || current.class != "genp" {
			return
		}
		sandboxID, ok := strings.CutPrefix(current.service, servicePrefix)
		if !ok {
			return
		}
		if filterSandboxID != "" && sandboxID != filterSandboxID {
			return
		}
		scope, name := parseAccount(current.account)
		ref := secrets.SecretRef{
			SandboxID: sandboxID,
			Name:      name,
			Scope:     scope,
		}
		if err := validateRef(ref); err != nil {
			return
		}
		meta := parseMetadataComment(current.comment)
		meta.Ref = ref
		items = append(items, meta)
	}

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "keychain:") {
			flush()
			current = rawItem{}
			inItem = true
			continue
		}
		if classVal, ok := strings.CutPrefix(line, "class:"); ok {
			current.class = strings.Trim(strings.TrimSpace(classVal), `"`)
			inItem = true
			continue
		}
		key, value, ok := parseAttributeLine(rawLine)
		if !ok {
			continue
		}
		switch key {
		case "svce":
			current.service = value
		case "acct":
			current.account = value
		case "icmt":
			current.comment = value
		}
	}
	flush()
	return items
}

func parseAttributeLine(rawLine string) (key, value string, ok bool) {
	trimmed := strings.TrimSpace(rawLine)
	if !strings.HasPrefix(trimmed, `"`) {
		return "", "", false
	}
	endKey := strings.IndexByte(trimmed[1:], '"')
	if endKey < 0 {
		return "", "", false
	}
	key = trimmed[1 : 1+endKey]
	rest := trimmed[1+endKey+1:]
	_, rawVal, found := strings.Cut(rest, "=")
	if !found {
		return "", "", false
	}
	rawVal = strings.TrimSpace(rawVal)
	if rawVal == "<NULL>" {
		return key, "", true
	}
	if strings.HasPrefix(rawVal, `"`) && strings.HasSuffix(rawVal, `"`) && len(rawVal) >= 2 {
		return key, unescapeKeychainQuoted(rawVal[1 : len(rawVal)-1]), true
	}
	if hexPart, hasHex := strings.CutPrefix(rawVal, "0x"); hasHex {
		hexToken, _, _ := strings.Cut(hexPart, " ")
		if decoded, decodedOK := tryDecodeHex(hexToken); decodedOK {
			return key, string(decoded), true
		}
	}
	return key, rawVal, true
}

func parseAccount(account string) (scope, name string) {
	if before, after, ok := strings.Cut(account, "/"); ok {
		return before, after
	}
	return "", account
}

func parseMetadataComment(comment string) secrets.SecretMeta {
	if comment == "" {
		return secrets.SecretMeta{}
	}
	var payload keychainMetadata
	if err := json.Unmarshal([]byte(comment), &payload); err != nil {
		return secrets.SecretMeta{}
	}
	var meta secrets.SecretMeta
	meta.Ref.Scope = payload.Scope
	if parsed, err := time.Parse(time.RFC3339Nano, payload.CreatedAt); err == nil {
		meta.CreatedAt = parsed
	}
	if parsed, err := time.Parse(time.RFC3339Nano, payload.UpdatedAt); err == nil {
		meta.UpdatedAt = parsed
	}
	return meta
}

func compareSecretMeta(left, right secrets.SecretMeta) int {
	if left.Ref.SandboxID != right.Ref.SandboxID {
		return strings.Compare(left.Ref.SandboxID, right.Ref.SandboxID)
	}
	if left.Ref.Name != right.Ref.Name {
		return strings.Compare(left.Ref.Name, right.Ref.Name)
	}
	return strings.Compare(left.Ref.Scope, right.Ref.Scope)
}
