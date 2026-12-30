package service

import "context"

// IsVideoLimitTarget validates numeric IDs without returning key material to
// the admin video console. Removing a rule for a deleted key is always allowed.
func (s *APIKeyService) IsVideoLimitTarget(ctx context.Context, scope string, id int64) bool {
	if id <= 0 {
		return false
	}
	if scope == "keys" {
		k, err := s.apiKeyRepo.GetByID(ctx, id)
		if err != nil || k == nil || k.GroupID == nil {
			return false
		}
		id = *k.GroupID
	} else if scope != "groups" {
		return false
	}
	group, err := s.groupRepo.GetByIDLite(ctx, id)
	return err == nil && group != nil && group.Platform == PlatformOpenAI
}
