package main

import (
	"errors"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// pieceCost is about what Go uses for one text in a list, with its share of what isn't collected yet.
const pieceCost = 128

// textWork runs the text and number functions that every app can call. The browser has its own version of
// each in hosted.js, and tests/fixtures/text.json holds both to the same answers. Positions and lengths
// count whole characters. hold counts memory that the work needs outside the call. The last result says whether
// there is such a function.
func textWork(kind string, arg func(int) any, hold func(int)) (any, bool) {
	text := func(i int) string { return arg(i).(string) }
	switch kind {
	case "split":
		pieces := strings.Count(text(0), text(1)) + 1
		if pieces > maxValueSize/64 {
			panic(callFailure{errValueSize})
		}
		hold(pieces * pieceCost)
		parts := strings.Split(text(0), text(1))
		items := make([]any, len(parts))
		for i, part := range parts {
			items[i] = part
		}
		return items, true
	case "join":
		items := arg(0).([]any)
		hold(len(items) * pieceCost)
		parts, size := make([]string, len(items)), 0
		for i, item := range items {
			parts[i] = item.(string)
			size += len(parts[i]) + len(text(1))
		}
		checkTextSize(size)
		return strings.Join(parts, text(1)), true
	case "replace":
		from, to := text(1), text(2)
		if from == "" {
			return text(0), true
		}
		if more := len(to) - len(from); more > 0 {
			checkTextSize(len(text(0)) + strings.Count(text(0), from)*more)
		}
		return strings.ReplaceAll(text(0), from, to), true
	case "find":
		at := strings.Index(text(0), text(1))
		if at < 0 {
			return nil, true
		}
		return int32(utf8.RuneCountInString(text(0)[:at])), true
	case "contains":
		return strings.Contains(text(0), text(1)), true
	case "starts_with":
		return strings.HasPrefix(text(0), text(1)), true
	case "ends_with":
		return strings.HasSuffix(text(0), text(1)), true
	case "slice":
		return sliceText(text(0), int(arg(1).(int32)), int(arg(2).(int32))), true
	case "upper":
		return changeCase(text(0), unicode.ToUpper), true
	case "lower":
		return changeCase(text(0), unicode.ToLower), true
	case "float_text":
		return floatText(arg(0).(float64)), true
	case "fixed_text":
		return fixedText(arg(0).(float64), int(arg(1).(int32))), true
	case "parse_int":
		clean := trimText(text(0))
		value, err := strconv.ParseInt(clean, 10, 32)
		if err != nil {
			return nil, true
		}
		return int32(value), true
	case "parse_float":
		clean := trimText(text(0))
		if !floatPattern.MatchString(clean) {
			return nil, true
		}
		value, _ := strconv.ParseFloat(clean, 64)
		if math.IsInf(value, 0) {
			return nil, true
		}
		return value + 0, true
	case "limit":
		if arg(0).(int32) == 1 {
			panic(callFailure{errDecimalLimit})
		}
		panic(callFailure{errLongLimit})
	case "to_decimal_Float":
		value, err := strconv.ParseFloat(fixedText(arg(0).(float64), 4), 64)
		if err != nil || !isDecimal(value) {
			panic(callFailure{errDecimalLimit})
		}
		return value + 0, true
	case "round_to":
		units := roundUnits(decimalUnits(arg(0)), int(arg(1).(int32)))
		if value := float64(units) / decimalUnit; math.Abs(value) <= maxDecimal {
			return value, true
		}
		panic(callFailure{errDecimalLimit})
	case "fixed_text_Decimal":
		return fixedDecimal(decimalUnits(arg(0)), int(arg(1).(int32))), true
	case "parse_long":
		value, err := strconv.ParseInt(trimText(text(0)), 10, 64)
		if err != nil || value > maxLong || value < -maxLong {
			return nil, true
		}
		return float64(value), true
	case "parse_decimal":
		return parseDecimal(trimText(text(0))), true
	case "utc_today":
		return time.Now().UTC().Format(time.DateOnly), true
	case "valid_date":
		_, ok := readDate(text(0))
		return ok, true
	case "add_days":
		if date, ok := readDate(text(0)); ok {
			return dateText(date.AddDate(0, 0, int(arg(1).(int32)))), true
		}
		return nil, true
	case "add_months":
		date, ok := readDate(text(0))
		if !ok {
			return nil, true
		}
		// Go carries 31 February into March, so move the first of the month and then find the day.
		first := time.Date(date.Year(), date.Month()+time.Month(arg(1).(int32)), 1, 0, 0, 0, 0, time.UTC)
		last := first.AddDate(0, 1, -1).Day()
		return dateText(first.AddDate(0, 0, min(date.Day(), last)-1)), true
	case "days_between":
		from, first := readDate(text(0))
		to, second := readDate(text(1))
		if !first || !second {
			return nil, true
		}
		return int32((to.Unix() - from.Unix()) / 86400), true
	case "weekday":
		date, ok := readDate(text(0))
		if !ok {
			return nil, true
		}
		return int32(date.Weekday()+6)%7 + 1, true
	case "compare":
		return int32(strings.Compare(text(0), text(1))), true
	}
	return nil, false
}

var floatPattern = regexp.MustCompile(`^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$`)

// checkTextSize refuses text that could never fit in the call, before making it here.
func checkTextSize(size int) {
	if size > maxOutsideBytes {
		panic(callFailure{errCallMemory})
	}
}

// trimText removes the same spaces as JavaScript's trim.
func trimText(text string) string {
	return strings.TrimFunc(text, func(r rune) bool {
		return (r != '\u0085' && unicode.IsSpace(r)) || r == '\ufeff'
	})
}

// sliceText returns the characters from start up to end. Positions outside the text stop at its ends.
func sliceText(text string, start, end int) string {
	first, last, position := len(text), len(text), 0
	for at := range text {
		if position == max(start, 0) {
			first = at
		}
		if position == max(end, 0) {
			last = at
			break
		}
		position++
	}
	if first >= last {
		return ""
	}
	return text[first:last]
}

// changeCase changes one letter into one letter, so the length stays the same.
func changeCase(text string, change func(rune) rune) string {
	return strings.Map(func(letter rune) rune {
		// The other form of these takes two characters: İ, and Greek letters with a small iota below.
		if letter == 'İ' || letter >= 'ᾀ' && letter <= 'ᾯ' && unicode.IsLower(letter) ||
			letter == 'ᾳ' || letter == 'ῃ' || letter == 'ῳ' {
			return letter
		}
		return change(letter)
	}, text)
}

// floatText writes a Float the way JavaScript does.
func floatText(value float64) string {
	size := math.Abs(value)
	switch {
	case math.IsNaN(value):
		return "NaN"
	case math.IsInf(value, 1):
		return "Infinity"
	case math.IsInf(value, -1):
		return "-Infinity"
	case value == 0:
		return "0"
	case size >= 1e21 || size < 1e-6:
		text := strconv.FormatFloat(value, 'e', -1, 64)
		// Go writes 1e-07 and JavaScript writes 1e-7.
		if at := len(text) - 2; text[at] == '0' && (text[at-1] == '-' || text[at-1] == '+') {
			text = text[:at] + text[at+1:]
		}
		return text
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// fixedText writes a Float with this many digits after the point. An exact half goes away from zero.
func fixedText(value float64, digits int) string {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) >= 1e21 {
		return floatText(value)
	}
	digits = min(max(digits, 0), 20)
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)
	exact := new(big.Rat).SetFloat64(math.Abs(value))
	exact.Mul(exact, new(big.Rat).SetInt(scale))
	exact.Add(exact, big.NewRat(1, 2))
	whole := new(big.Int).Quo(exact.Num(), exact.Denom())
	text := whole.String()
	if len(text) <= digits {
		text = strings.Repeat("0", digits+1-len(text)) + text
	}
	if digits > 0 {
		text = text[:len(text)-digits] + "." + text[len(text)-digits:]
	}
	if value < 0 && whole.Sign() != 0 {
		text = "-" + text
	}
	return text
}

const (
	maxLong     = 1<<53 - 1
	maxDecimal  = 500_000_000_000
	decimalUnit = 10_000
)

var (
	errLongLimit    = errors.New("a number went past the largest or smallest Long, 9,007,199,254,740,991 or -9,007,199,254,740,991")
	errDecimalLimit = errors.New("a number went past the largest or smallest Decimal, 500 billion or -500 billion")
)

// isWide says which types take 8 bytes. Long and Decimal are whole numbers held in a Float, which is
// exact this far.
func isWide(kind string) bool { return kind == "Float" || kind == "Long" || kind == "Decimal" }

func isDecimal(value float64) bool {
	return math.Abs(value) <= maxDecimal && toUnits(value)/decimalUnit == value
}

// toUnits gives a Decimal as a whole number of ten thousandths. For large values the product can land
// halfway between two of them, and only the right one gives the value back.
func toUnits(value float64) float64 {
	near := math.Round(value * decimalUnit)
	for _, units := range []float64{near, near - 1, near + 1} {
		if units/decimalUnit == value {
			return units
		}
	}
	return near
}

func decimalUnits(value any) int64 { return int64(toUnits(value.(float64))) }

// roundUnits rounds a count of ten thousandths to this many digits. A half goes away from zero.
func roundUnits(units int64, digits int) int64 {
	step := int64(1)
	for range 4 - min(max(digits, 0), 4) {
		step *= 10
	}
	if units < 0 {
		return (units - step/2) / step * step
	}
	return (units + step/2) / step * step
}

func fixedDecimal(units int64, digits int) string {
	digits = min(max(digits, 0), 20)
	units = roundUnits(units, digits)
	sign := ""
	if units < 0 {
		sign, units = "-", -units
	}
	text := sign + strconv.FormatInt(units/decimalUnit, 10)
	if digits == 0 {
		return text
	}
	places := strconv.FormatInt(decimalUnit+units%decimalUnit, 10)[1:] + strings.Repeat("0", 16)
	return text + "." + places[:digits]
}

var decimalPattern = regexp.MustCompile(`^([+-]?)([0-9]*)(?:\.([0-9]*))?$`)

func parseDecimal(text string) any {
	match := decimalPattern.FindStringSubmatch(text)
	if match == nil || match[2]+match[3] == "" {
		return nil
	}
	places := strings.TrimRight(match[3], "0")
	if len(places) > 4 {
		return nil
	}
	units, err := strconv.ParseInt(match[2]+places+strings.Repeat("0", 4-len(places)), 10, 64)
	if err != nil || units > maxDecimal*decimalUnit {
		return nil
	}
	if match[1] == "-" {
		units = -units
	}
	return float64(units) / decimalUnit
}

var datePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}(T[0-9:.Z+-]*)?$`)

// readDate reads the day from a date such as 2026-12-31, or from a full time.
func readDate(text string) (time.Time, bool) {
	if !datePattern.MatchString(text) {
		return time.Time{}, false
	}
	date, err := time.Parse(time.DateOnly, text[:10])
	return date, err == nil && date.Year() > 0
}

func dateText(date time.Time) any {
	if date.Year() < 1 || date.Year() > 9999 {
		return nil
	}
	return date.Format(time.DateOnly)
}
