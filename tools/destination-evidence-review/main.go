// destination-evidence-review checks supplied evidence, never a live destination.
package main

import (
	"flag"
	"io"
	"os"
	"strconv"
	"strings"
)

type expectations struct {
	source, binary, arch, profile, root, destination, staging, kernel string
	uid                                                               uint32
}

func parseOptions(args []string) (expectations, bool) {
	var e expectations
	f := flag.NewFlagSet("destination-evidence-review", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&e.source, "source-digest", "", "expected source digest")
	f.StringVar(&e.binary, "binary-digest", "", "expected binary digest")
	f.StringVar(&e.arch, "arch", "", "expected native amd64 or arm64")
	f.StringVar(&e.profile, "profile", "", "expected xfs or btrfs")
	f.StringVar(&e.root, "root-identity", "", "expected canonical device:inode:mount hex identity")
	f.StringVar(&e.destination, "destination-policy", "", "expected destination policy digest")
	f.StringVar(&e.staging, "staging-policy", "", "expected staging policy digest")
	f.StringVar(&e.kernel, "kernel", "", "expected kernel release")
	uid := f.String("uid", "", "expected non-root uid and euid")
	exit := f.String("exit-code", "", "separately observed process exit, must be 0")
	if f.Parse(args) != nil || f.NArg() != 0 {
		return e, false
	}
	seen := map[string]bool{}
	f.Visit(func(v *flag.Flag) { seen[v.Name] = true })
	// flag accepts repeated flags; count parsed options separately to refuse them.
	count := 0
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") || args[i] == "--" {
			return e, false
		}
		count++
		if !strings.Contains(args[i], "=") {
			i++
		}
	}
	n, err := strconv.ParseUint(*uid, 10, 32)
	e.uid = uint32(n)
	return e, count == len(seen) && len(seen) == 10 && seen["exit-code"] && *exit == "0" &&
		err == nil && strconv.FormatUint(n, 10) == *uid && e.valid()
}

const successJSON = "{\"status\":\"consistent_pending_owner_review\",\"coordinator_enabled\":false}\n"
const refusal = "destination evidence review refused\n"

// All refusals have the same diagnostic; neither inputs nor underlying errors escape.
func run(args []string, in io.Reader, out, diagnostic io.Writer) int {
	e, ok := parseOptions(args)
	if !ok || review(in, e) != nil {
		_, _ = io.WriteString(diagnostic, refusal)
		return 1
	}
	if n, err := io.WriteString(out, successJSON); err != nil || n != len(successJSON) {
		_, _ = io.WriteString(diagnostic, refusal)
		return 1
	}
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
