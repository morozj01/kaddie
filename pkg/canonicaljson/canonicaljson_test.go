package canonicaljson_test

import (
	"bufio"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
)

func transform(t *testing.T, in string) string {
	t.Helper()
	out, err := canonicaljson.Transform([]byte(in))
	if err != nil {
		t.Fatalf("Transform(%q): %v", in, err)
	}
	return string(out)
}

func numberFromBits(t *testing.T, hexBits string) string {
	t.Helper()
	bits, err := strconv.ParseUint(hexBits, 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	f := math.Float64frombits(bits)
	return transform(t, strconv.FormatFloat(f, 'e', -1, 64))
}

func TestRFC8785Structures(t *testing.T) {
	in := `{
  "numbers": [333333333.33333329, 1E30, 4.50, 2e-3, 0.000000000000000000000000001],
  "string": "\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/",
  "literals": [null, true, false]
}`
	want := `{"literals":[null,true,false],"numbers":[333333333.3333333,1e+30,4.5,0.002,1e-27],"string":"€$\u000f\nA'B\"\\\\\"/"}`
	if got := transform(t, in); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestRFC8785KeySortUTF16(t *testing.T) {
	in := `{
  "\u20ac": "Euro Sign",
  "\r": "Carriage Return",
  "\ufb33": "Hebrew Letter Dalet With Dagesh",
  "1": "One",
  "\ud83d\ude00": "Emoji: Grinning Face",
  "\u0080": "Control",
  "\u00f6": "Latin Small Letter O With Diaeresis"
}`
	want := "{\"\\r\":\"Carriage Return\",\"1\":\"One\",\"\u0080\":\"Control\",\"ö\":\"Latin Small Letter O With Diaeresis\"," +
		"\"€\":\"Euro Sign\",\"😀\":\"Emoji: Grinning Face\",\"דּ\":\"Hebrew Letter Dalet With Dagesh\"}"
	if got := transform(t, in); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestRFC8785NumberTable(t *testing.T) {
	for _, c := range []struct{ bits, want string }{
		{"0000000000000000", "0"},
		{"8000000000000000", "0"},
		{"0000000000000001", "5e-324"},
		{"8000000000000001", "-5e-324"},
		{"7fefffffffffffff", "1.7976931348623157e+308"},
		{"ffefffffffffffff", "-1.7976931348623157e+308"},
		{"4340000000000000", "9007199254740992"},
		{"c340000000000000", "-9007199254740992"},
		{"4430000000000000", "295147905179352830000"},
		{"44b52d02c7e14af5", "9.999999999999997e+22"},
		{"44b52d02c7e14af6", "1e+23"},
		{"44b52d02c7e14af7", "1.0000000000000001e+23"},
		{"444b1ae4d6e2ef4e", "999999999999999700000"},
		{"444b1ae4d6e2ef4f", "999999999999999900000"},
		{"444b1ae4d6e2ef50", "1e+21"},
		{"3eb0c6f7a0b5ed8c", "9.999999999999997e-7"},
		{"3eb0c6f7a0b5ed8d", "0.000001"},
		{"41b3de4355555553", "333333333.3333332"},
		{"41b3de4355555554", "333333333.33333325"},
		{"41b3de4355555555", "333333333.3333333"},
		{"41b3de4355555556", "333333333.3333334"},
		{"41b3de4355555557", "333333333.33333343"},
		{"becbf647612f3696", "-0.0000033333333333333333"},
		{"43143ff3c1cb0959", "1424953923781206.2"},
	} {
		if got := numberFromBits(t, c.bits); got != c.want {
			t.Errorf("bits %s: got %s, want %s", c.bits, got, c.want)
		}
	}
}

func TestNumberFormatting(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"-0", "0"},
		{"-0.0", "0"},
		{"0e5", "0"},
		{"1", "1"},
		{"1.0", "1"},
		{"100", "100"},
		{"1e2", "100"},
		{"1E+2", "100"},
		{"123456789012345678901", "123456789012345680000"},
		{"1e21", "1e+21"},
		{"1e20", "100000000000000000000"},
		{"0.000001", "0.000001"},
		{"0.0000001", "1e-7"},
		{"1.5e-7", "1.5e-7"},
		{"123e-9", "1.23e-7"},
		{"-1.5", "-1.5"},
		{"0.1", "0.1"},
		{"1e-400", "0"},
		{"5e-324", "5e-324"},
		{"1e308", "1e+308"},
	} {
		if got := transform(t, c.in); got != c.want {
			t.Errorf("%s: got %s, want %s", c.in, got, c.want)
		}
	}
}

func TestStringEscaping(t *testing.T) {
	var ctl strings.Builder
	for i := range 0x20 {
		ctl.WriteByte(byte(i))
	}
	in, err := canonicaljson.Marshal(ctl.String() + `"\/<>&` + "\u2028\u2029\u007f\u00e9")
	if err != nil {
		t.Fatal(err)
	}
	want := `"\u0000\u0001\u0002\u0003\u0004\u0005\u0006\u0007\b\t\n\u000b\f\r\u000e\u000f` +
		`\u0010\u0011\u0012\u0013\u0014\u0015\u0016\u0017\u0018\u0019\u001a\u001b\u001c\u001d\u001e\u001f` +
		`\"\\/<>&` + "\u2028\u2029\u007f\u00e9" + `"`
	if string(in) != want {
		t.Fatalf("got  %s\nwant %s", in, want)
	}
	if got := transform(t, `"\ud83d\ude00\u00E9\/"`); got != "\"😀é/\"" {
		t.Fatalf("got %s", got)
	}
}

func TestStructure(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{" \t\r\n null ", "null"},
		{"[]", "[]"},
		{"{}", "{}"},
		{`[ 1 , [ ] , { } ]`, "[1,[],{}]"},
		{`{"b":{"z":1,"a":2},"a":[{"y":true,"x":false}]}`, `{"a":[{"x":false,"y":true}],"b":{"a":2,"z":1}}`},
		{`{"":1,"a":2}`, `{"":1,"a":2}`},
		{`{"a":1,"\u0061b":2}`, `{"a":1,"ab":2}`},
	} {
		if got := transform(t, c.in); got != c.want {
			t.Errorf("%s: got %s, want %s", c.in, got, c.want)
		}
	}
}

func TestRejects(t *testing.T) {
	for name, in := range map[string]string{
		"empty":               "",
		"whitespace only":     "  ",
		"trailing data":       `{} {}`,
		"trailing garbage":    `1 x`,
		"trailing comma arr":  `[1,]`,
		"trailing comma obj":  `{"a":1,}`,
		"unterminated arr":    `[1`,
		"unterminated obj":    `{"a":1`,
		"unterminated str":    `"abc`,
		"missing colon":       `{"a" 1}`,
		"non-string key":      `{1:2}`,
		"duplicate key":       `{"a":1,"a":2}`,
		"duplicate via esc":   `{"a":1,"\u0061":2}`,
		"duplicate nested":    `{"x":{"k":1,"k":1}}`,
		"leading zero":        `01`,
		"plus sign":           `+1`,
		"bare dot":            `.5`,
		"trailing dot":        `1.`,
		"bare exponent":       `1e`,
		"hex":                 `0x10`,
		"NaN":                 `NaN`,
		"Infinity":            `Infinity`,
		"overflow":            `1e309`,
		"negative overflow":   `-1e400`,
		"huge integer":        "1" + strings.Repeat("0", 400),
		"single quotes":       `'a'`,
		"bad literal":         `tru`,
		"bad escape":          `"\x"`,
		"raw control":         "\"a\x01b\"",
		"raw newline":         "\"a\nb\"",
		"invalid utf8":        "\"\xff\"",
		"truncated utf8":      "\"\xe2\x82\"",
		"overlong utf8":       "\"\xc0\x80\"",
		"encoded surrogate":   "\"\xed\xa0\x80\"",
		"lone high surrogate": `"\ud83d"`,
		"high then text":      `"\ud83dx"`,
		"high then non-low":   `"\ud83d\u0041"`,
		"lone low surrogate":  `"\ude00"`,
		"low then high":       `"\ude00\ud83d"`,
		"bad hex":             `"\u12g4"`,
		"short hex":           `"\u12"`,
		"invalid utf8 key":    "{\"\xff\":1}",
		"lone surrogate key":  `{"\ud800":1}`,
		"too deep":            strings.Repeat("[", 1001) + strings.Repeat("]", 1001),
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := canonicaljson.Transform([]byte(in)); err == nil {
				t.Fatalf("accepted %q as %s", in, out)
			}
		})
	}
}

func TestDepthLimitBoundary(t *testing.T) {
	in := strings.Repeat("[", 1000) + strings.Repeat("]", 1000)
	if got := transform(t, in); got != in {
		t.Fatal("depth 1000 not preserved")
	}
}

func TestIdempotent(t *testing.T) {
	for _, in := range []string{
		`{"b":[1.50,2e3,-0],"a":"\u00e9\ud83d\ude00\u0007","c":{"z":null,"y":1E21}}`,
		`[0.0000001,123456789012345678901,"\/"]`,
		"\"\u2028\"",
	} {
		once := transform(t, in)
		if twice := transform(t, once); twice != once {
			t.Errorf("not idempotent: %s then %s", once, twice)
		}
	}
}

func TestMarshal(t *testing.T) {
	type rec struct {
		Zeta  string         `json:"zeta"`
		Alpha float64        `json:"alpha"`
		Extra map[string]int `json:"extra"`
		Tag   string         `json:"tag"`
	}
	got, err := canonicaljson.Marshal(rec{Zeta: "a<b&c", Alpha: 1.0, Extra: map[string]int{"y": 2, "x": 1}, Tag: "\u2028"})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"alpha\":1,\"extra\":{\"x\":1,\"y\":2},\"tag\":\"\u2028\",\"zeta\":\"a<b&c\"}"
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if _, err := canonicaljson.Marshal(math.NaN()); err == nil {
		t.Fatal("NaN accepted")
	}
	if _, err := canonicaljson.Marshal(make(chan int)); err == nil {
		t.Fatal("chan accepted")
	}
}

func TestCyberphoneFiles(t *testing.T) {
	inputs, err := filepath.Glob("testdata/input/*.json")
	if err != nil || len(inputs) == 0 {
		t.Fatalf("no testdata: %v", err)
	}
	for _, in := range inputs {
		name := filepath.Base(in)
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join("testdata", "output", name))
			if err != nil {
				t.Fatal(err)
			}
			got, err := canonicaljson.Transform(src)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("got  %s\nwant %s", got, want)
			}
			if again, err := canonicaljson.Transform(got); err != nil || string(again) != string(got) {
				t.Fatalf("not idempotent: %s, %v", again, err)
			}
		})
	}
}

func TestCyberphoneES6Numbers(t *testing.T) {
	f, err := os.Open("testdata/es6numbers.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		bits, want, ok := strings.Cut(line, ",")
		if !ok {
			t.Fatalf("malformed line %q", line)
		}
		if got := numberFromBits(t, bits); got != want {
			t.Errorf("bits %s: got %s, want %s", bits, got, want)
		}
		n++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if n < 400 {
		t.Fatalf("only %d vectors", n)
	}
}
