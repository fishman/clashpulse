package subscriptions

import "testing"

func TestParseUsageToleratesProviderQuirks(t *testing.T) {
	want := Usage{Upload: 1, Download: 2, Total: 1000, ExpiresAt: 9}
	for _, header := range []string{
		"upload=1; download=2; total=1000; expire=9",
		"upload=1; download=2; total=1000; expire=9;",         // trailing semicolon
		"upload=1; download=2; total=1000; expire=9; extra=x", // unknown key
		"upload=1; download=2; total=1000; expire=",           // empty value
		"Upload=1;Download=2;TOTAL=1000;expire=9",
		"upload=1; download=2; total=1e3; expire=9", // float form
	} {
		if got := parseUsage(header); got == nil || *got != want {
			t.Errorf("%q = %+v, want %+v", header, got, want)
		}
	}
	if got := parseUsage("upload=1; download=2; total=1000; expire="); got == nil || got.Total != 1000 || got.ExpiresAt != 0 {
		t.Errorf("empty expire dropped the volume: %+v", got)
	}
	for _, header := range []string{"", "upload=not-a-number", "garbage", "extra=1"} {
		if got := parseUsage(header); got != nil {
			t.Errorf("%q = %+v, want none", header, got)
		}
	}
}
