package service

import (
	"fmt"
	"strings"
)

// ValidateSet cross-validates a full set of loaded specs (#16): every
// depends_on name must exist in the set, the graph must be acyclic, and
// a [health] table must carry at least one probe when present. Returns
// one error naming every problem found.
func ValidateSet(specs []*Spec) error {
	byName := map[string]*Spec{}
	var problems []string
	for _, s := range specs {
		if byName[s.Name] != nil {
			problems = append(problems, fmt.Sprintf("duplicate service name %q", s.Name))
			continue
		}
		byName[s.Name] = s
		if !s.Health.HasProbe() && (s.Health.Log != "" || s.Health.TCP != "" || s.Health.TimeoutSecs != 0 || s.Health.IntervalSecs != 0) {
			if s.Health.Log == "" && s.Health.TCP == "" {
				problems = append(problems, fmt.Sprintf("%s: [health] set but has no probe (log or tcp)", s.Name))
			}
		}
		for _, dep := range s.DependsOn {
			if dep == s.Name {
				problems = append(problems, fmt.Sprintf("%s: depends on itself", s.Name))
				continue
			}
			if _, ok := byName[dep]; !ok {
				problems = append(problems, fmt.Sprintf("%s: depends on unknown service %q", s.Name, dep))
			}
		}
	}
	if msg := findCycle(specs); msg != "" {
		problems = append(problems, msg)
	}
	if len(problems) > 0 {
		return fmt.Errorf("service set invalid: %s", strings.Join(problems, "; "))
	}
	return nil
}

// TopoOrder returns the services in dependency order (dependencies
// before dependents). Ties keep the input order for determinism. The
// caller must have validated the set (cycles are detected here too and
// returned as an error).
func TopoOrder(specs []*Spec) ([]*Spec, error) {
	byName := map[string]*Spec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	var (
		out   []*Spec
		state = map[string]int{} // 0=unvisited 1=visiting 2=done
		visit func(s *Spec) error
	)
	visit = func(s *Spec) error {
		switch state[s.Name] {
		case 1:
			return fmt.Errorf("dependency cycle involving %q", s.Name)
		case 2:
			return nil
		}
		state[s.Name] = 1
		for _, dep := range s.DependsOn {
			d, ok := byName[dep]
			if !ok {
				return fmt.Errorf("%s: unknown dependency %q", s.Name, dep)
			}
			if err := visit(d); err != nil {
				return err
			}
		}
		state[s.Name] = 2
		out = append(out, s)
		return nil
	}
	for _, s := range specs {
		if err := visit(s); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// findCycle returns a human-readable cycle description, or "" if the
// graph is clean.
func findCycle(specs []*Spec) string {
	byName := map[string]*Spec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	state := map[string]int{}
	var walk func(s *Spec, chain []string) string
	walk = func(s *Spec, chain []string) string {
		switch state[s.Name] {
		case 1:
			return "dependency cycle: " + strings.Join(append(chain, s.Name), " -> ")
		case 2:
			return ""
		}
		state[s.Name] = 1
		for _, dep := range s.DependsOn {
			d, ok := byName[dep]
			if !ok {
				continue
			}
			if msg := walk(d, append(chain, s.Name)); msg != "" {
				return msg
			}
		}
		state[s.Name] = 2
		return ""
	}
	for _, s := range specs {
		if msg := walk(s, nil); msg != "" {
			return msg
		}
	}
	return ""
}
