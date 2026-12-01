package contract

import (
	"context"
	"testing"
)

func TestBuiltInContractSuitePasses100Percent(t *testing.T) {
	rep, err := NewRunner().Execute(context.Background())
	if err != nil {
		t.Fatalf("contract runner failed: %v", err)
	}
	for _, c := range rep.Cases {
		if !c.Passed {
			t.Errorf("contract case failed [%s] %s: %s", c.Tier, c.Name, c.Detail)
		}
	}
	if !rep.OverallPassed || rep.P0PassRate != 100 || rep.P1PassRate < 95 {
		t.Fatalf("contract gate failed: P0=%.1f%% (%d/%d) P1=%.1f%% (%d/%d) P2=%d/%d",
			rep.P0PassRate, rep.P0Passed, rep.P0Total,
			rep.P1PassRate, rep.P1Passed, rep.P1Total,
			rep.P2Passed, rep.P2Total)
	}
	t.Logf("Contract suite passed: P0=%d/%d (%.0f%%), P1=%d/%d (%.0f%%), P2=%d/%d",
		rep.P0Passed, rep.P0Total, rep.P0PassRate,
		rep.P1Passed, rep.P1Total, rep.P1PassRate,
		rep.P2Passed, rep.P2Total)
}
