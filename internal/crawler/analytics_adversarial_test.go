package crawler

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8MultiByteSafe(t *testing.T) {
	jp := strings.Repeat("人工知能解説🚀", 80) // > 500 bytes, multi-byte runes
	if len(jp) <= 500 {
		t.Fatalf("test string too short: %d", len(jp))
	}
	cut := TruncateUTF8(jp, 500)
	if len(cut) > 500 {
		t.Fatalf("expected <=500 bytes, got %d", len(cut))
	}
	if !utf8.ValidString(cut) {
		t.Fatalf("TruncateUTF8 produced invalid UTF-8 string!")
	}
	if len(cut) < 496 {
		t.Fatalf("TruncateUTF8 cut too aggressively: %d", len(cut))
	}
}
