package money

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		want BRL
	}{
		{"150.75", 15075}, {"150.7", 15070}, {"150", 15000}, {"0.01", 1},
		{" 80.00 ", 8000}, // surrounding spaces are trimmed
		{"-2.5", -250},
	}
	for _, c := range cases {
		in, want := c.in, c.want
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "99.999", "1.", ".5", "abc", "1,50", "-",
		"+5", "--5", "1.-5", "1.+5", "1. 5", "١٢", // signs and non-ASCII digits used to slip through
		"92233720368547758.08", "99999999999999999999",
	} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func TestFormat(t *testing.T) {
	if s := BRL(123456).String(); s != "1234.56" {
		t.Errorf("String = %s", s)
	}
	if s := BRL(123456789).Display(); s != "R$ 1.234.567,89" {
		t.Errorf("Display = %s", s)
	}
	if s := BRL(5).Display(); s != "R$ 0,05" {
		t.Errorf("Display = %s", s)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	var v struct{ Amount BRL }
	if err := json.Unmarshal([]byte(`{"Amount": 150.75}`), &v); err != nil || v.Amount != 15075 {
		t.Fatalf("unmarshal: %v %d", err, v.Amount)
	}
	out, _ := json.Marshal(v)
	if string(out) != `{"Amount":150.75}` {
		t.Errorf("marshal = %s", out)
	}
}

// FuzzParse checks that any accepted amount is plain decimal text, survives
// a round trip through String, and that nothing panics.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"150.75", "-2.5", "0", "1.", "--5", "1.-5", "+5", "92233720368547758.07"} {
		f.Add(s)
	}
	plain := regexp.MustCompile(`^-?[0-9]+(\.[0-9]{1,2})?$`)
	f.Fuzz(func(t *testing.T, s string) {
		v, err := Parse(s)
		if err != nil {
			return
		}
		if !plain.MatchString(strings.TrimSpace(s)) {
			t.Fatalf("accepted %q as %d", s, v)
		}
		back, err := Parse(v.String())
		if err != nil || back != v {
			t.Fatalf("%q -> %d -> %q -> %d, %v", s, v, v.String(), back, err)
		}
	})
}
