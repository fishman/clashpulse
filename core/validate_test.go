package core

import "testing"

func TestCheckWebURL(t *testing.T) {
	for raw, want := range map[string][2]bool{ // {ok for any, ok for https only}
		"https://example.com/x":      {true, true},
		"http://example.com/x":       {true, false},
		"ftp://example.com":          {false, false},
		"https://u:p@example.com":    {false, false},
		"https://example.com/#frag":  {false, false},
		"https://example.com/\nx":    {false, false},
		"https:opaque":               {false, false},
		"https://":                   {false, false},
		"":                           {false, false},
	} {
		if got := CheckWebURL(raw, false) == nil; got != want[0] {
			t.Errorf("%q: any = %t", raw, got)
		}
		if got := CheckWebURL(raw, true) == nil; got != want[1] {
			t.Errorf("%q: https only = %t", raw, got)
		}
	}
}

func TestControlAndTargetChecks(t *testing.T) {
	if !HasControl("a\x00b") || !HasControl("a\nb") || HasControl("a b\t") {
		t.Fatal("HasControl")
	}
	if !UnsafeTarget("a,b") || !UnsafeTarget("a\tb") || UnsafeTarget("group name") {
		t.Fatal("UnsafeTarget")
	}
}
