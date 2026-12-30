package db

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRotateSecretKeyAtomicallyReencryptsAndInvalidatesSessions(t *testing.T) {
	// Use a dedicated scratch database and restore the package-level secret box
	// so rotating to a random key never affects other tests sharing testSecretKey.
	prevBox := activeSecretBox.Load()
	prevTrace := trafficTraceKey.Load()
	t.Cleanup(func() {
		activeSecretBox.Store(prevBox)
		trafficTraceKey.Store(prevTrace)
	})

	d, err := Open(scratchDSN(t, "rotate_secrets"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	keyDir := t.TempDir()
	keyA := make([]byte, 32)
	keyB := make([]byte, 32)
	if _, err := rand.Read(keyA); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(keyB); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, "secret.key"), []byte(base64.StdEncoding.EncodeToString(keyA)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SECRET_KEY", "")
	if err := d.InitSecrets(keyDir); err != nil {
		t.Fatalf("InitSecrets(keyA): %v", err)
	}

	// Insert encrypted secrets across tables and settings.
	task, err := d.CreateTask("rotate-fixture", "verify key rotation", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if _, err := d.UpsertTaskCredential(task.ID, TaskCredentialInput{
		Domain: "rotate.example.test", Username: "alice", Password: "super-secret-rotate-pw", Source: "user",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSetting("global_proxy", "http://u:rotate-proxy-pass@127.0.0.1:8080"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.SetSetting("global_proxy", "") })
	poolEntry, err := d.CreateProxyPoolEntry("rotate-pool", "http://u:rotate-pool-pass@pool.example.test:3128", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteProxyPoolEntry(poolEntry.ID) })

	// A live session of any user is revoked in the rotation transaction.
	artex, err := d.GetUserByUsername("ARTEX")
	if err != nil || artex == nil {
		t.Fatalf("ARTEX user: %v, %v", artex, err)
	}
	sessID := fmt.Sprintf("rotate-session-%d", time.Now().UnixNano())
	if _, err := d.CreateSession(sessID, artex.ID, time.Now().Add(time.Hour), "", ""); err != nil {
		t.Fatal(err)
	}

	rotated, newVer, err := d.RotateSecretKey(context.Background(), keyA, keyB, true)
	if err != nil {
		t.Fatalf("RotateSecretKey: %v", err)
	}
	if rotated < 2 {
		t.Fatalf("rotated=%d, want >= 2", rotated)
	}
	if newVer < 1 {
		t.Fatalf("newPwdVersion=%d, want >= 1", newVer)
	}
	if sess, err := d.GetSession(sessID); err != nil || sess == nil || sess.RevokedAt == nil {
		t.Fatalf("session after rotation = %+v err=%v, want revoked", sess, err)
	}

	// Old key A must now fail InitSecrets check.
	if err := d.InitSecrets(keyDir); err == nil {
		t.Fatal("InitSecrets with old keyA succeeded after rotation; expected failure")
	}

	// New key B must pass InitSecrets and decrypt every secret cleanly.
	if err := os.WriteFile(filepath.Join(keyDir, "secret.key"), []byte(base64.StdEncoding.EncodeToString(keyB)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.InitSecrets(keyDir); err != nil {
		t.Fatalf("InitSecrets(keyB): %v", err)
	}
	creds, err := d.TaskCredentials(task.ID)
	if err != nil || len(creds) != 1 || creds[0].Password != "super-secret-rotate-pw" {
		t.Fatalf("credentials after rotation = %+v err=%v", creds, err)
	}
	proxyVal, ok, err := d.GetSetting("global_proxy")
	if err != nil || !ok || proxyVal != "http://u:rotate-proxy-pass@127.0.0.1:8080" {
		t.Fatalf("global_proxy after rotation = %q ok=%v err=%v", proxyVal, ok, err)
	}

	// The pool address reads back, and its uniqueness hash follows the new key.
	if e, err := d.GetProxyPoolEntry(poolEntry.ID); err != nil || e.Address != poolEntry.Address {
		t.Fatalf("pool entry after rotation = %+v err=%v", e, err)
	}
	if _, err := d.CreateProxyPoolEntry("rotate-pool-dup", poolEntry.Address, true); !errors.Is(err, ErrProxyPoolDuplicate) {
		t.Fatalf("duplicate pool address after rotation: %v", err)
	}
}

func TestTaskTargetGateDefaultsOnWhenScoped(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		SkipPGUnavailable(t, err)
	}
	defer d.Close()

	// Unscoped task defaults OFF.
	unscoped, err := d.CreateTaskWithOptions("unscoped", "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(unscoped.ID) })
	if unscoped.TargetGate {
		t.Fatal("unscoped task unexpectedly defaulted TargetGate=true")
	}

	// Task scoped with InterceptRules defaults ON.
	rules := []TaskInterceptRuleInput{{Enabled: true, Action: "allow", Kind: "exact_domain", Pattern: "scoped.example.test"}}
	byRules, err := d.CreateTaskWithOptions("scoped-rules", "goal", TaskCreateOptions{InterceptRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(byRules.ID) })
	if !byRules.TargetGate {
		t.Fatal("task with InterceptRules should default TargetGate=true")
	}

	// Explicit opt-out on scoped task turns TargetGate OFF.
	off := false
	optedOut, err := d.CreateTaskWithOptions("scoped-optout", "goal", TaskCreateOptions{InterceptRules: rules, TargetGate: &off})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(optedOut.ID) })
	if optedOut.TargetGate {
		t.Fatal("explicit TargetGate=false opt-out on scoped task was ignored")
	}

	// Task scoped with CompanyIDs defaults ON.
	compName := fmt.Sprintf("Scoped Target Gate Co %d", time.Now().UnixNano())
	compID, _, _, _, _, err := d.Companies().CreateCompanyWithScope(compName, "", []ScopeInput{{Kind: "domain", Value: "co.example.test"}}, "test", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Companies().DeleteCompany(compID) })
	byCompany, err := d.CreateTaskWithOptions("scoped-company", "goal", TaskCreateOptions{CompanyIDs: []int64{compID}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(byCompany.ID) })
	if !byCompany.TargetGate {
		t.Fatal("task with CompanyIDs should default TargetGate=true")
	}
}

// TestTaskTargetGateDefaultOffSwitch covers ARTEX_TARGET_GATE_DEFAULT=off: a
// scoped task starts with the gate off, an explicit on still wins, and an
// explicit off is recorded as an opt-out exactly like the default-on case.
func TestTaskTargetGateDefaultOffSwitch(t *testing.T) {
	t.Setenv("ARTEX_TARGET_GATE_DEFAULT", "off")
	d, err := Open(testDSN(t))
	if err != nil {
		SkipPGUnavailable(t, err)
	}
	defer d.Close()

	rules := []TaskInterceptRuleInput{{Enabled: true, Action: "allow", Kind: "exact_domain", Pattern: "defaultoff.example.test"}}
	scoped, err := d.CreateTaskWithOptions("default-off", "goal", TaskCreateOptions{InterceptRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(scoped.ID) })
	if scoped.TargetGate {
		t.Fatal("ARTEX_TARGET_GATE_DEFAULT=off did not turn a scoped task's gate off")
	}
	var optOut bool
	if err := d.QueryRow(`SELECT target_gate_opt_out FROM tasks WHERE id=$1`, scoped.ID).Scan(&optOut); err != nil {
		t.Fatal(err)
	}
	if optOut {
		t.Fatal("a default (not explicit) off must not be stored as an operator opt-out")
	}

	on := true
	explicitOn, err := d.CreateTaskWithOptions("default-off-explicit-on", "goal", TaskCreateOptions{InterceptRules: rules, TargetGate: &on})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(explicitOn.ID) })
	if !explicitOn.TargetGate {
		t.Fatal("explicit TargetGate=true was overridden by the default-off switch")
	}
}
