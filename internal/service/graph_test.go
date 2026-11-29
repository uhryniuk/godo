package service

import (
	"strings"
	"testing"
)

func sp(name string, deps ...string) *Spec {
	return &Spec{Name: name, DependsOn: deps}
}

func TestValidateSetUnknownDep(t *testing.T) {
	err := ValidateSet([]*Spec{sp("web", "db")})
	if err == nil || !strings.Contains(err.Error(), `unknown service "db"`) {
		t.Errorf("unknown dep must be named: %v", err)
	}
}

func TestValidateSetSelfDep(t *testing.T) {
	err := ValidateSet([]*Spec{sp("me", "me")})
	if err == nil || !strings.Contains(err.Error(), "depends on itself") {
		t.Errorf("self dep must be named: %v", err)
	}
}

func TestValidateSetDuplicateNames(t *testing.T) {
	err := ValidateSet([]*Spec{sp("a"), sp("a")})
	if err == nil || !strings.Contains(err.Error(), `duplicate service name "a"`) {
		t.Errorf("dupes must be named: %v", err)
	}
}

func TestValidateSetCleanPasses(t *testing.T) {
	if err := ValidateSet([]*Spec{sp("db"), sp("web", "db")}); err != nil {
		t.Errorf("clean set rejected: %v", err)
	}
}

func TestTopoOrderDiamond(t *testing.T) {
	specs := []*Spec{
		sp("a"),
		sp("b", "a"),
		sp("c", "a"),
		sp("web", "b", "c"),
	}
	out, err := TopoOrder(specs)
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string]int{}
	for i, s := range out {
		pos[s.Name] = i
	}
	if !(pos["a"] < pos["b"] && pos["a"] < pos["c"] && pos["b"] < pos["web"] && pos["c"] < pos["web"]) { //nolint:staticcheck // readability: keep the ordering chain explicit
		t.Errorf("topo order wrong: %v", pos)
	}
}

func TestTopoOrderCycle(t *testing.T) {
	_, err := TopoOrder([]*Spec{sp("a", "b"), sp("b", "a")})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("cycle must error: %v", err)
	}
}
