package main

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"yggdrasil/internal/strictjson"
)

const maxReport = 64 << 10
const reportFormat = "ygg.destination-qualification.v1"

var errRefused = errors.New("destination evidence review refused")
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var runPattern = regexp.MustCompile(`^dq-[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`)

// Linux utsname.release has at most 64 bytes. Require a numeric release prefix
// and a conservative printable suffix, not whitespace or arbitrary log text.
var kernelPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?[-+._a-zA-Z0-9]*$`)

var fixtureNames = [...]string{
	"admission", "receive-typescript", "stage-python", "reject-header",
	"reject-grant", "retain-truncated", "retain-trailing", "refuse-replay",
}

// Mirror the producer's closed report schema, including zero/false/empty fields.
// requiredFields below independently requires every tagged field recursively.
type report struct {
	Format             string      `json:"format"`
	Status             string      `json:"status"`
	Platform           platform    `json:"platform"`
	SourceDigest       string      `json:"source_digest"`
	BinaryDigest       string      `json:"binary_digest"`
	Profile            string      `json:"selected_profile"`
	DestinationPolicy  string      `json:"destination_policy_digest"`
	StagingPolicy      string      `json:"staging_policy_digest"`
	Observation        observation `json:"observation"`
	RunID              string      `json:"run_id"`
	Fixtures           []outcome   `json:"fixtures"`
	Cleanup            string      `json:"cleanup"`
	ErrorCode          string      `json:"error_code"`
	CoordinatorEnabled bool        `json:"coordinator_enabled"`
}

type platform struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Kernel string `json:"kernel"`
	UID    uint32 `json:"uid"`
	EUID   uint32 `json:"euid"`
}

type observation struct {
	RootIdentity    string `json:"root_identity"`
	Filesystem      string `json:"filesystem"`
	Profile         string `json:"profile"`
	InodeAccounting string `json:"inode_accounting"`
}

type outcome struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Code   string `json:"code"`
}

func profileDetails(profile string) (name, inodes string) {
	switch profile {
	case "xfs":
		return "xfs-internal-log-zero-rt-capacity/direct-pcie-nvme", ""
	case "btrfs":
		return "btrfs-singleton-ordinary-fsid-writable-subvolume/direct-pcie-nvme", "dynamic_not_reported"
	}
	return "", ""
}

func validRootIdentity(identity string) bool {
	parts := strings.Split(identity, ":")
	if len(parts) != 3 {
		return false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 16, 64)
		if err != nil || strconv.FormatUint(n, 16) != part || i > 0 && n == 0 {
			return false
		}
	}
	return true
}

func (e expectations) valid() bool {
	name, _ := profileDetails(e.profile)
	return digestPattern.MatchString(e.source) && digestPattern.MatchString(e.binary) &&
		digestPattern.MatchString(e.destination) && digestPattern.MatchString(e.staging) &&
		(e.arch == "amd64" || e.arch == "arm64") && name != "" &&
		validRootIdentity(e.root) && e.uid != 0 && len(e.kernel) <= 64 && kernelPattern.MatchString(e.kernel)
}

func review(in io.Reader, e expectations) error {
	if !e.valid() {
		return errRefused
	}
	data, err := io.ReadAll(io.LimitReader(in, maxReport+1))
	if err != nil || len(data) > maxReport {
		return errRefused
	}
	var r report
	if strictjson.Decode(data, &r) != nil || !requiredFields(data, reflect.TypeOf(r)) {
		return errRefused
	}
	name, inodes := profileDetails(e.profile)
	if r.Format != reportFormat || r.Status != "fixtures_passed_pending_owner_review" ||
		r.Platform.OS != "linux" || r.Platform.Arch != e.arch || r.Platform.Kernel != e.kernel ||
		r.Platform.UID != e.uid || r.Platform.EUID != e.uid ||
		r.SourceDigest != e.source || r.BinaryDigest != e.binary || r.Profile != e.profile ||
		r.DestinationPolicy != e.destination || r.StagingPolicy != e.staging ||
		r.Observation.RootIdentity != e.root || r.Observation.Filesystem != e.profile ||
		r.Observation.Profile != name || r.Observation.InodeAccounting != inodes ||
		!runPattern.MatchString(r.RunID) || r.Cleanup != "verified_removed" ||
		r.ErrorCode != "" || r.CoordinatorEnabled || len(r.Fixtures) != len(fixtureNames) {
		return errRefused
	}
	for i, name := range fixtureNames {
		if r.Fixtures[i].Name != name || r.Fixtures[i].Status != "passed" || r.Fixtures[i].Code != "" {
			return errRefused
		}
	}
	return nil
}

// strictjson rejects null, unknown, duplicate and mis-cased fields, but permits
// omissions. Check presence against the same schema, including every array item.
// Called only after strict decoding has established types and bounded nesting.
func requiredFields(data []byte, typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil {
			return false
		}
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			value, ok := fields[field.Tag.Get("json")]
			if !ok || !requiredFields(value, field.Type) {
				return false
			}
		}
	case reflect.Slice:
		var values []json.RawMessage
		if json.Unmarshal(data, &values) != nil {
			return false
		}
		for _, value := range values {
			if !requiredFields(value, typ.Elem()) {
				return false
			}
		}
	}
	return true
}
