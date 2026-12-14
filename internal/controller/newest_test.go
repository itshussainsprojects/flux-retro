package controller

import (
	"strings"
	"testing"
)

// Spec: FLX-17 — a ranged policy gets a second, open one beside it, which
// never reaches Git and goes when the range goes.
func TestNewestPolicy(t *testing.T) {
	const file = "apps/podinfo.yaml"
	ranged := P + `policy: "semver:^6.0.0"`
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated, ranged)})
	e.reconcile()

	pols := e.policies()
	own, past := pols["podinfo-app"], pols["podinfo-app.newest"]
	if len(pols) != 2 || own.Spec.Policy.SemVer == nil || past.Spec.Policy.SemVer == nil {
		t.Fatalf("policies = %v", pols)
	}
	if own.Spec.Policy.SemVer.Range != "^6.0.0" || past.Spec.Policy.SemVer.Range != "*" {
		t.Fatalf("ranges = %q and %q", own.Spec.Policy.SemVer.Range, past.Spec.Policy.SemVer.Range)
	}
	if past.Spec.ImageRepositoryRef.Name != own.Spec.ImageRepositoryRef.Name || len(e.repos()) != 1 {
		t.Fatalf("the second policy has its own repository: %v", e.repos())
	}

	got := e.remote.File(file)
	if strings.Count(got, "$imagepolicy") != 1 || !strings.Contains(got, `{"$imagepolicy": "default:podinfo-app"}`) {
		t.Fatalf("markers in Git:\n%s", got)
	}

	// Nothing more to do on the next pass.
	e.sync(file)
	e.reconcile()
	n := e.remote.Commits()
	e.reconcile()
	if e.writes != 0 || e.remote.Commits() != n {
		t.Fatalf("a settled workload caused %d writes and %d commits", e.writes, e.remote.Commits()-n)
	}

	// An open range has nothing to look past.
	e.push(map[string]string{file: strings.Replace(e.remote.File(file), "semver:^6.0.0", "semver:*", 1)})
	e.sync(file)
	e.reconcile()
	pols = e.policies()
	if _, still := pols["podinfo-app.newest"]; still || len(pols) != 1 {
		t.Fatalf("policies after opening the range = %v", pols)
	}
}
