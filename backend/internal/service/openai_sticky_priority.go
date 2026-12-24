package service

import "context"

// A session is an affinity hint within a priority tier, not a permanent override.
// Stateful previous_response_id and guardian-owner bindings are checked separately.
func (s *OpenAIGatewayService) openAIStickyHasHigherPriorityCandidate(ctx context.Context, bound *Account, req OpenAIAccountScheduleRequest) bool {
	if s == nil || bound == nil || req.DisableStickyEscape || req.PreserveStickyBinding {
		return false
	}
	accounts, err := s.listSchedulableAccounts(ctx, req.GroupID, req.Platform)
	if err != nil {
		return false
	}
	scheduler := &defaultOpenAIAccountScheduler{service: s}
	for i := range accounts {
		candidate := &accounts[i]
		if candidate.ID == bound.ID || candidate.Priority >= bound.Priority || !candidate.IsSchedulable() {
			continue
		}
		if _, excluded := req.ExcludedIDs[candidate.ID]; excluded {
			continue
		}
		// Use the same capability, quota, group and transport gates as selection.
		if !s.openAIAccountMatchesSchedulingGroup(candidate, req.GroupID) ||
			!isOpenAICompatibleAccountEligibleForRequest(ctx, candidate, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability) ||
			!scheduler.isAccountRequestCompatible(ctx, candidate, req) ||
			!scheduler.isAccountTransportCompatible(candidate, req.RequiredTransport) {
			continue
		}
		return true
	}
	return false
}
