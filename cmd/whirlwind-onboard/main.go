// whirlwind-onboard inspects a local repository and can run one approved smoke
// check through the standalone offline verifier.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
)

type result struct {
	Mode       string                       `json:"mode"`
	Repository policy.RepositoryFingerprint `json:"repository"`
	Smoke      *smokeResult                 `json:"smoke,omitempty"`
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("whirlwind onboard", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	machine := flags.Bool("json", false, "print a versioned JSON result")
	smokeID := flags.String("smoke", "", "run a single eligible candidate by ID")
	approve := flags.String("approve", "", "approve the exact fingerprint from inspection")
	image := flags.String("image", "", "use an operator-approved, already local image by digest")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: whirlwind onboard [--json] [--smoke ID --approve FINGERPRINT --image IMAGE@sha256:DIGEST] PROJECT")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("onboard requires exactly one local Git checkout path")
	}
	switch {
	case *smokeID == "" && (*approve != "" || *image != ""):
		return errors.New("--approve and --image require --smoke")
	case *smokeID != "" && (*approve == "" || !model.IsOfflineDockerImage(*image)):
		return errors.New("--smoke requires --approve with the inspected fingerprint and --image with an exact digest")
	}
	root := flags.Arg(0)
	if caller := os.Getenv("WHIRLWIND_ONBOARD_CALLER"); caller != "" && !filepath.IsAbs(root) {
		root = filepath.Join(caller, root)
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	fingerprint, err := policy.InspectRepository(ctx, root)
	if err != nil {
		return err
	}
	output := result{Mode: "inspect", Repository: fingerprint}
	if *smokeID != "" {
		output.Mode = "smoke"
		output.Smoke = runSmoke(ctx, root, fingerprint, *smokeID, *approve, *image)
	}
	if *machine {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(output); err != nil {
			return err
		}
	} else {
		printResult(out, output)
	}
	if output.Smoke != nil && output.Smoke.Status != "pass" {
		return fmt.Errorf("onboarding smoke %s", output.Smoke.Status)
	}
	return nil
}

func printResult(w io.Writer, output result) {
	r := output.Repository
	fmt.Fprintf(w, "Committed HEAD %s\nGit tree %s\nFingerprint %s\n", r.Commit, r.Tree, r.Fingerprint)
	for _, component := range r.Components {
		fmt.Fprintf(w, "\n%s in %q\n", component.Language, component.Directory)
		printEvidence(w, component.Evidence)
	}
	for _, c := range r.Candidates {
		fmt.Fprintf(w, "\n%s in %q  [%s confidence, %s]\n  argv %q\n", c.Kind, c.Directory, c.Confidence, c.ID, c.Argv)
		printEvidence(w, c.Evidence)
		if c.Smoke {
			fmt.Fprintln(w, "  Eligible for an explicitly approved offline smoke check.")
		}
	}
	for _, warning := range r.Warnings {
		fmt.Fprintf(w, "\nWarning %q\n", warning)
	}
	if output.Smoke == nil {
		fmt.Fprintln(w, "\nInspection only. No repository commands ran.")
		return
	}
	smoke := output.Smoke
	fmt.Fprintf(w, "\nSmoke %s  %s\n", smoke.CandidateID, smoke.Status)
	if smoke.Reason != "" {
		fmt.Fprintf(w, "  %q\n", smoke.Reason)
	}
	if smoke.EvidenceDirectory != "" {
		fmt.Fprintf(w, "  Evidence %q\n", smoke.EvidenceDirectory)
	}
}
func printEvidence(w io.Writer, evidence []policy.Evidence) {
	for _, e := range evidence {
		fmt.Fprintf(w, "  %q — %s\n", e.Path, e.Reason)
	}
}
