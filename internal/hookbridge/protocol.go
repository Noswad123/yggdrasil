// Package hookbridge defines a defer-only managed-hook protocol. Context is
// correlation/scope metadata, never permission to attach or an authentication token.
package hookbridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"yggdrasil/internal/strictjson"
)

const (
	Version            = 1
	Mode               = "defer"
	EnvKey             = "YGGDRASIL_LIFECYCLE_ATTACHMENT_V1"
	MaxEnvBytes        = 16 << 10
	MaxDescriptorBytes = 8 << 10
	MaxExecutableBytes = 64 << 20
	MaxStderrBytes     = 8 << 10
)

var ErrContext = errors.New("controlled hook context refused")

type Descriptor struct {
	Version int    `json:"version"`
	Mode    string `json:"mode"`
	EnvKey  string `json:"env_key"`
}

func Capabilities() Descriptor { return Descriptor{Version, Mode, EnvKey} }

func DecodeDescriptor(data []byte) (Descriptor, error) {
	var d Descriptor
	if len(data) > MaxDescriptorBytes || strictjson.Decode(data, &d) != nil || d != Capabilities() {
		return Descriptor{}, ErrContext
	}
	return d, nil
}

type Context struct {
	Version        int             `json:"version"`
	Mode           string          `json:"mode"`
	CommonDir      string          `json:"common_dir"`
	CommonIdentity string          `json:"common_identity"`
	DataRoot       string          `json:"data_root"`
	Target         string          `json:"target"`
	BaseCommit     string          `json:"base_commit"`
	OperationID    string          `json:"operation_id"`
	Nonce          string          `json:"nonce"`
	DeadlineUnixMS int64           `json:"deadline_unix_ms"`
	Consent        json.RawMessage `json:"consent"`
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func canonicalPath(p string) bool {
	return p != "" && len(p) <= 4096 && utf8.ValidString(p) && !strings.ContainsRune(p, 0) && filepath.IsAbs(p) && filepath.Clean(p) == p
}

func validContext(c Context, now time.Time) bool {
	if c.Version != Version || c.Mode != Mode || !canonicalPath(c.CommonDir) || !canonicalPath(c.DataRoot) || !canonicalPath(c.Target) || !uuid.MatchString(c.OperationID) || !uuid.MatchString(c.Nonce) || c.CommonIdentity == "" || len(c.CommonIdentity) > 256 || !utf8.ValidString(c.CommonIdentity) || len(c.Consent) == 0 {
		return false
	}
	if len(c.BaseCommit) != 40 && len(c.BaseCommit) != 64 {
		return false
	}
	for _, r := range c.BaseCommit {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	if c.DeadlineUnixMS <= now.UnixMilli() || c.DeadlineUnixMS > now.Add(120*time.Second).UnixMilli() {
		return false
	}
	var consent map[string]json.RawMessage
	return strictjson.Decode(c.Consent, &consent) == nil && consent != nil
}

func Encode(c Context, now time.Time) (string, error) {
	if !validContext(c, now) {
		return "", ErrContext
	}
	data, err := json.Marshal(c)
	if err != nil {
		return "", ErrContext
	}
	encoded := base64.RawURLEncoding.EncodeToString(data)
	if len(encoded) > MaxEnvBytes {
		return "", ErrContext
	}
	// Validate after encoding too: invalid typed strings may otherwise undergo
	// lossy JSON conversion. Typed consent is independently checked by the caller.
	if _, err := Decode(encoded, now); err != nil {
		return "", err
	}
	return encoded, nil
}

func Decode(encoded string, now time.Time) (Context, error) {
	var c Context
	if encoded == "" || len(encoded) > MaxEnvBytes {
		return c, ErrContext
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || strictjson.Decode(data, &c) != nil || !validContext(c, now) {
		return Context{}, ErrContext
	}
	return c, nil
}

// Scrub removes every inherited copy; controlled Git installs exactly one fresh
// value. Case variants are rejected by the coordinator rather than forwarded.
func Scrub(env []string) []string {
	out := make([]string, 0, len(env))
	for _, value := range env {
		key, _, _ := strings.Cut(value, "=")
		if !strings.EqualFold(key, EnvKey) {
			out = append(out, value)
		}
	}
	return out
}

type contextKey struct{}

// Carry is process-local plumbing; only the native mutation runner exports the
// encoded context. Read probes and capability queries must not inherit it.
func Carry(ctx context.Context, encoded string) context.Context {
	return context.WithValue(ctx, contextKey{}, encoded)
}
func Carried(ctx context.Context) string { value, _ := ctx.Value(contextKey{}).(string); return value }
