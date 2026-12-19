package httpapi

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestVerifyLocalPushReferenceRequiresReceiptCommitAndTree(t *testing.T) {
	commit := strings.Repeat("a", 40)
	tree := strings.Repeat("b", 40)
	delivery := &model.LocalDelivery{Branch: "whirlwind/plan-1", DeliveryCommit: commit, Tree: tree}
	var calls [][]string
	run := func(args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		switch {
		case reflect.DeepEqual(args, []string{"check-ref-format", "refs/heads/whirlwind/plan-1"}):
			return "", nil
		case reflect.DeepEqual(args, []string{"rev-parse", "--verify", "--end-of-options", "refs/heads/whirlwind/plan-1^{commit}"}):
			return commit, nil
		case reflect.DeepEqual(args, []string{"rev-parse", "--verify", "--end-of-options", commit + "^{tree}"}):
			return tree, nil
		default:
			return "", errors.New("unexpected Git inspection")
		}
	}
	if err := verifyLocalPushReferenceWith(delivery, run); err != nil {
		t.Fatalf("verify accepted branch reference: %v", err)
	}
	if len(calls) != 3 {
		t.Fatalf("Git inspections = %#v, want ref validation, commit lookup, tree lookup", calls)
	}

	changed := *delivery
	runChanged := func(args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "^{commit}") {
			return strings.Repeat("c", 40), nil
		}
		return run(args...)
	}
	if err := verifyLocalPushReferenceWith(&changed, runChanged); err == nil || !strings.Contains(err.Error(), "no longer points at the receipt commit") {
		t.Fatalf("changed branch reference error = %v, want commit mismatch", err)
	}
	runChangedTree := func(args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "^{tree}") {
			return strings.Repeat("c", 40), nil
		}
		return run(args...)
	}
	if err := verifyLocalPushReferenceWith(delivery, runChangedTree); err == nil || !strings.Contains(err.Error(), "no longer matches the receipt tree") {
		t.Fatalf("changed tree error = %v, want tree mismatch", err)
	}
}
