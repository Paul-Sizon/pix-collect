package money

import (
	"encoding/json"
	"testing"
)

func TestParse(t *testing.T) {
	cases := map[string]BRL{"150.75": 15075, "150.7": 15070, "150": 15000, "0.01": 1, " 80.00 ": 8000, "-2.5": -250}
	for in, want := range cases {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "99.999", "1.", ".5", "abc", "1,50"} {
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
