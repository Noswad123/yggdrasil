package handoff

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	MaxPathDepth      = 128
	MaxComponentBytes = 255
)

// ValidatePaths validates a bounded explicit file selection using the same
// portable collision rules as manifests. It neither discovers nor approves paths.
func ValidatePaths(paths []string) error {
	if paths == nil {
		return ErrInvalidManifest
	}
	if len(paths) > MaxFiles {
		return ErrLimitExceeded
	}
	return validatePaths(paths)
}

// PathKey is only a conservative comparison key for an individually valid path.
// Never use the returned spelling to open a file or as source authority.
func PathKey(path string) (string, error) {
	if err := validatePaths([]string{path}); err != nil {
		return "", err
	}
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(path))), nil
}

// ValidateInventory checks a declared inventory, not physical capture completeness.
func ValidateInventory(files []File) error {
	return validateInventory(files)
}

func validateFile(file File) error {
	if len(file.Path) > MaxPathBytes || file.Size > MaxFileBytes {
		return ErrLimitExceeded
	}
	if file.Size < 0 || !digestPattern.MatchString(file.SHA256) || file.Mode != Regular && file.Mode != Executable {
		return ErrInvalidManifest
	}
	if file.Size == 0 {
		empty := sha256.Sum256(nil)
		if file.SHA256 != hex.EncodeToString(empty[:]) {
			return ErrInvalidManifest
		}
	}
	return nil
}

func validateInventory(files []File) error {
	if files == nil {
		return ErrInvalidManifest
	}
	if len(files) > MaxFiles {
		return ErrLimitExceeded
	}
	paths := make([]string, len(files))
	var total, encoded int64
	for i, file := range files {
		if err := validateFile(file); err != nil {
			return err
		}
		total += file.Size
		// Bound aggregate encoding before marshaling the whole manifest or building
		// a path trie. Each individual entry is already bounded above.
		data, err := json.Marshal(file)
		if err != nil {
			return ErrInvalidManifest
		}
		encoded += int64(len(data)) + 1
		if total > MaxTotalBytes || encoded > MaxManifestBytes {
			return ErrLimitExceeded
		}
		paths[i] = file.Path
	}
	return validatePaths(paths)
}

// A component trie keeps collision checks linear in total path bytes; storing
// every full prefix would grow quadratically for deeply nested paths.
type pathNode struct {
	spelling string
	file     bool
	children map[string]*pathNode
}

func validatePaths(paths []string) error {
	root := pathNode{}
	var total int
	fold := cases.Fold()
	for i, path := range paths {
		if len(path) > MaxPathBytes {
			return ErrLimitExceeded
		}
		total += len(path)
		if total > MaxManifestBytes {
			return ErrLimitExceeded
		}
		if path == "" || !utf8.ValidString(path) || i > 0 && paths[i-1] >= path {
			return ErrInvalidPath
		}
		parts := strings.Split(path, "/")
		if len(parts) > MaxPathDepth {
			return ErrLimitExceeded
		}
		node := &root
		for j, part := range parts {
			if len(part) > MaxComponentBytes {
				return ErrLimitExceeded
			}
			if part == "" || part == "." || part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || strings.ContainsAny(part, `\:<>"|?*`) {
				return ErrInvalidPath
			}
			for _, r := range part {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					return ErrInvalidPath
				}
			}
			key := norm.NFC.String(fold.String(norm.NFC.String(part)))
			if key == ".git" || reservedDevice(key) {
				return ErrInvalidPath
			}
			last := j == len(parts)-1
			if node.children == nil {
				node.children = make(map[string]*pathNode)
			}
			child, exists := node.children[key]
			if exists {
				if child.spelling != part || child.file || last {
					return ErrInvalidPath
				}
			} else {
				child = &pathNode{spelling: part, file: last}
				node.children[key] = child
			}
			node = child
		}
	}
	return nil
}

func reservedDevice(component string) bool {
	// Compatibility folding here is only a conservative reserved-name check;
	// transported spellings and ordinary collision keys are never rewritten.
	base := strings.SplitN(norm.NFKC.String(component), ".", 2)[0]
	base = strings.TrimRight(base, " .")
	switch base {
	case "con", "prn", "aux", "nul", "conin$", "conout$":
		return true
	}
	return len(base) == 4 && (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) && base[3] >= '1' && base[3] <= '9'
}
