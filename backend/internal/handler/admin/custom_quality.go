package admin

import "github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"

// QualityProbe exposes only the fixed-account transport to the admin extension.
func (h *AccountHandler) QualityProbe() probe.Prepare {
	if h == nil || h.accountTestService == nil {
		return nil
	}
	return h.accountTestService.PrepareQualityProbe
}
