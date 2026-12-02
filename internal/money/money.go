// Package money holds BRL amounts as integer cents, so reconciliation never
// compares floats. On the wire an amount is a plain JSON number (150.75).
package money

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// BRL is an amount in centavos.
type BRL int64

// Parse reads "150.75", "150.7" or "150" into cents, with an optional
// leading minus. Only ASCII digits are accepted around the dot, so "+5",
// "--5" or "1.-5" are errors rather than surprising amounts. More than two
// decimal places is an error, because the Pix API rejects them.
func Parse(s string) (BRL, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty amount")
	}
	in := s
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")

	whole, frac, hasDot := strings.Cut(s, ".")
	if !digits(whole) || (hasDot && !digits(frac)) {
		return 0, fmt.Errorf("malformed amount %q", in)
	}
	if len(frac) > 2 {
		return 0, fmt.Errorf("amount %q has more than two decimal places", in)
	}
	for len(frac) < 2 {
		frac += "0"
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w > (math.MaxInt64-99)/100 {
		return 0, fmt.Errorf("amount %q is out of range", in)
	}
	f, _ := strconv.ParseInt(frac, 10, 64) // two digits, checked above
	v := BRL(w*100 + f)
	if neg {
		v = -v
	}
	return v, nil
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// String formats as "150.75", the form both the API and the CSVs use.
func (b BRL) String() string {
	sign := ""
	v := int64(b)
	if v < 0 {
		sign, v = "-", -v
	}
	return fmt.Sprintf("%s%d.%02d", sign, v/100, v%100)
}

// Display formats for people: "R$ 1.234,56".
func (b BRL) Display() string {
	v := int64(b)
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	whole := strconv.FormatInt(v/100, 10)
	var groups []string
	for len(whole) > 3 {
		groups = append([]string{whole[len(whole)-3:]}, groups...)
		whole = whole[:len(whole)-3]
	}
	groups = append([]string{whole}, groups...)
	return fmt.Sprintf("%sR$ %s,%02d", sign, strings.Join(groups, "."), v%100)
}

func (b BRL) MarshalJSON() ([]byte, error) { return []byte(b.String()), nil }

func (b *BRL) UnmarshalJSON(data []byte) error {
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("amount: %w", err)
	}
	v, err := Parse(n.String())
	if err != nil {
		return err
	}
	*b = v
	return nil
}
