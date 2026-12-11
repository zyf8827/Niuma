package domain

import "testing"

func TestCompareVersion_OrdersDottedNumbers(t *testing.T) {
	// Each version in this line is greater than the one before it.
	ascending := []string{"2", "2.5", "2.5.1", "2.5.2", "2.5.9", "2.5.10", "2.5.10.7", "2.6", "3", "10.0"}
	for i := 1; i < len(ascending); i++ {
		lower, upper := ascending[i-1], ascending[i]
		if c, err := CompareVersion(upper, lower); err != nil || c <= 0 {
			t.Fatalf("CompareVersion(%q, %q) = %d, %v; want greater", upper, lower, c, err)
		}
		if c, err := CompareVersion(lower, upper); err != nil || c >= 0 {
			t.Fatalf("CompareVersion(%q, %q) = %d, %v; want less", lower, upper, c, err)
		}
	}

	// A leading v, letter case and surrounding space do not make a different version.
	if c, err := CompareVersion("v2.5.10", " 2.5.10 "); err != nil || c != 0 {
		t.Fatalf("CompareVersion(v2.5.10, 2.5.10) = %d, %v; want equal", c, err)
	}
	if c, err := CompareVersion("2.5.0", "2.5"); err != nil || c != 0 {
		t.Fatalf("CompareVersion(2.5.0, 2.5) = %d, %v; want equal", c, err)
	}
	if c, err := CompareVersion("V2026.12", "2026.12"); err != nil || c != 0 {
		t.Fatalf("CompareVersion(V2026.12, 2026.12) = %d, %v; want equal", c, err)
	}
}

func TestCompareVersion_RanksASuffixedSegmentBelowTheBareOne(t *testing.T) {
	ascending := []string{"2.5.0", "2.5.1-alpha", "2.5.1-beta.2", "2.5.1-beta.10", "2.5.1", "2.5.2"}
	for i := 1; i < len(ascending); i++ {
		lower, upper := ascending[i-1], ascending[i]
		if c, err := CompareVersion(upper, lower); err != nil || c <= 0 {
			t.Fatalf("CompareVersion(%q, %q) = %d, %v; want greater", upper, lower, c, err)
		}
	}
}

func TestCompareVersion_RejectsWhatItCannotOrder(t *testing.T) {
	for _, version := range []string{"", "  ", "v", "V", "latest", "2.x", "2..1", ".2", "2.", "2 .5", "２.５"} {
		if err := ValidateVersion(version); err == nil {
			t.Fatalf("ValidateVersion(%q) accepted a number that cannot be ordered", version)
		}
	}
	if err := ValidateVersion("2.5.1"); err != nil {
		t.Fatalf("ValidateVersion(2.5.1) = %v, want nil", err)
	}
	// A digit run too long for a number is refused rather than compared as text.
	if err := ValidateVersion("2.12345678901234567890"); err == nil {
		t.Fatal("ValidateVersion accepted a segment of twenty digits")
	}
	if _, err := CompareVersion("2.5", "release"); err == nil {
		t.Fatal("CompareVersion(2.5, release) must fail")
	}
}
