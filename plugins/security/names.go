package security

import (
	"context"
	"strconv"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	domain "github.com/lengzhao/taskloom/domain/security"
)

// The database coordination lock covers both the lookup and the write.
func (s *Service) availableName(ctx context.Context, p identity.Principal, create bool) (string, error) {
	if p.Name == "" {
		return "", nil
	}
	names, err := s.d.Principals.PrincipalNames(ctx, p.Tenant, p.Kind, p.OwnerID, p.ID)
	if err != nil {
		return "", err
	}
	used := make(map[string]bool, len(names))
	for _, n := range names {
		used[domain.NameKey(n)] = true
	}
	taken := func(name string) bool { return used[domain.NameKey(name)] }
	if !taken(p.Name) {
		return p.Name, nil
	}
	if p.Kind == "agent" {
		return "", fault.Conflict("agent_name_taken")
	}
	if !create {
		return "", fault.Conflict("user_name_taken")
	}
	base := []rune(p.Name)
	for i := 2; ; i++ {
		suffix := "(" + strconv.Itoa(i) + ")"
		candidate := string(base[:min(len(base), domain.MaxNameRunes-len(suffix))]) + suffix
		if !taken(candidate) {
			return candidate, nil
		}
	}
}
func (s *Service) createPrincipal(ctx context.Context, p identity.Principal) error {
	name, err := s.availableName(ctx, p, true)
	if err != nil {
		return err
	}
	p.Name = name
	return s.d.Principals.CreatePrincipal(ctx, p)
}
func (s *Service) renamePrincipal(ctx context.Context, tenant, id, name string) error {
	p, err := s.d.Principals.Resolve(ctx, tenant, id)
	if err != nil {
		return err
	}
	p.Name = name
	if _, err = s.availableName(ctx, p, false); err != nil {
		return err
	}
	return s.d.Principals.RenamePrincipal(ctx, tenant, id, name)
}
