package cmd

import (
	"strings"
	"testing"
)

// The verb — not a flag — decides whether anything is written.
//
// A write selected by a flag makes the destructive invocation differ from the safe one by a few
// characters at the END of a line: read last, copied first, and indistinguishable in a shell
// history or a runbook until you get to the end. And `init` is the word every reader of
// terraform or git takes to mean the cheap, local, idempotent thing, so it cannot name the verb
// that builds a VPC and an EKS control plane.
func TestVerbs_AreThePlanApplyDestroySet(t *testing.T) {
	got := map[string]bool{}
	for _, c := range rootCmd.Commands() {
		got[c.Name()] = true
	}
	for _, want := range []string{"plan", "apply", "destroy", "check", "version"} {
		if !got[want] {
			t.Errorf("command %q is not registered", want)
		}
	}
	// Every one of these must be GONE, not aliased. A deprecation shim would keep a confusing
	// verb alive and let a stale runbook go on working while meaning something different.
	//
	//   init      reads as the cheap local step; `plan` and `apply` carry whether anything is written
	//   preflight ┐ merged into `check`, which looks up whether a cluster exists rather than
	//   doctor    ┘ making the operator answer that question to pick a command
	//   upgrade   deleted; `apply` did strictly more. It only ran `git pull` in the local
	//             catalog checkout, while apply's acquire phase runs `gh repo sync` against
	//             upstream FIRST and then pulls — so `upgrade` could not even fetch the
	//             changes it existed to fetch.
	for _, gone := range []string{"init", "preflight", "doctor", "upgrade"} {
		if got[gone] {
			t.Errorf("`%s` is still registered — these are replacements, not aliases", gone)
		}
	}
}

// No command may carry an --apply flag. The verb decides whether anything is written, and a
// flag that decides it too puts the difference between the safe and the destructive invocation
// back at the end of the line.
func TestVerbs_NoCommandCarriesAnApplyFlag(t *testing.T) {
	for _, c := range rootCmd.Commands() {
		if f := c.Flags().Lookup("apply"); f != nil {
			t.Errorf("%q has an --apply flag; the verb is what decides whether anything is written", c.Name())
		}
	}
}

// plan must be read-only, and it must say so. This is the property the whole shape rests on: if
// plan can write, naming the intent as the verb has bought nothing.
func TestPlan_IsReadOnlyAndSaysSo(t *testing.T) {
	if !strings.Contains(planCmd.Long, "Read-only") {
		t.Error("plan's help must state that it is read-only")
	}
	if strings.Contains(strings.ToLower(applyCmd.Long), "dry-run") {
		t.Error("apply's help must not describe itself as a dry-run — it writes")
	}
	// apply has to be explicit that it spends money: the verb names the intent, and the help
	// names the cost.
	if !strings.Contains(applyCmd.Long, "spends real money") {
		t.Error("apply's help must say plainly that it spends real money")
	}
}

// destroy and its safe mode (--dry-run) differ only at the end of the line, so destroy asks
// before it acts. --yes is for CI; the interactive path asks for the cluster NAME rather than
// y/n, because y/n is answered by reflex and the failure this guards is a reflex failure.
func TestDestroy_HasAConfirmationPathAndADryRun(t *testing.T) {
	for _, want := range []string{"yes", "dry-run", "force-buckets"} {
		if destroyCmd.Flags().Lookup(want) == nil {
			t.Errorf("destroy is missing --%s", want)
		}
	}
	if !strings.Contains(destroyCmd.Long, "--yes") {
		t.Error("destroy's help must name --yes, or a scripted teardown has no documented path")
	}
}
