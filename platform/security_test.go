package platform

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeSecurityAlertSeverity(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw      string
		want     SecurityAlertSeverity
		wantRank int
	}{
		{raw: "critical", want: SecurityAlertSeverityCritical, wantRank: 4},
		{raw: "CRITICAL", want: SecurityAlertSeverityCritical, wantRank: 4},
		{raw: "high", want: SecurityAlertSeverityHigh, wantRank: 3},
		{raw: "medium", want: SecurityAlertSeverityMedium, wantRank: 2},
		{raw: "moderate", want: SecurityAlertSeverityMedium, wantRank: 2},
		{raw: " low ", want: SecurityAlertSeverityLow, wantRank: 1},
		{raw: "", want: SecurityAlertSeverityUnknown, wantRank: 0},
		{raw: "informational", want: SecurityAlertSeverityUnknown, wantRank: 0},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, NormalizeSecurityAlertSeverity(tc.raw))
		assert.Equal(t, tc.wantRank, SecurityAlertSeverityRank(tc.want))
	}
}
