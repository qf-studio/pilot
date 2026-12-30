package secretpatterns

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestPatterns_NonEmptyAndParsed(t *testing.T) {
	patterns := Patterns()
	if len(patterns) == 0 {
		t.Fatal("expected at least one pattern from patterns.txt")
	}
	for _, p := range patterns {
		if p == "" {
			t.Error("Patterns() returned an empty pattern string")
		}
	}
}

func TestRegexes_CompileAndMatchKnownShapes(t *testing.T) {
	regexes := Regexes()
	if len(regexes) != len(Patterns()) {
		t.Fatalf("expected %d compiled regexes, got %d", len(Patterns()), len(regexes))
	}

	cases := []string{
		"ghp_" + repeat("a1B2c3", 6), // 36 chars
		"pdl_live_abcdefghijklmnopqrstuvwxyz",
		"AKIAABCDEFGHIJKLMNOP",
		"123456789:AA" + repeat("a", 33), // Telegram bot token
	}
	for _, c := range cases {
		matched := false
		for _, re := range regexes {
			if re.MatchString(c) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("expected %q to match at least one secret pattern", c)
		}
	}
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

func TestRedact(t *testing.T) {
	telegram := "123456789:AA" + repeat("a", 33)
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"telegram token in URL", "Get https://api.telegram.org/bot" + telegram + "/getMe: EOF", "Get https://api.telegram.org/bot" + Redacted + "/getMe: EOF"},
		{"github token", "auth ghp_" + repeat("a1B2c3", 6) + " failed", "auth " + Redacted + " failed"},
		{"two secrets", telegram + " " + telegram, Redacted + " " + Redacted},
		{"no secret", "plain log line 12345:short", "plain log line 12345:short"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Redact(tt.in); got != tt.want {
				t.Errorf("Redact(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// mutation pin: the patterns.txt header drifts from the pattern list (stale "plain literal prefix" claim, missing logging/alerts consumers) -> this test fails
func TestPatternsFile_HeaderMatchesPatternsAndConsumers(t *testing.T) {
	var header []string
	for _, line := range strings.Split(patternsFile, "\n") {
		if strings.HasPrefix(line, "#") {
			header = append(header, line)
		}
	}
	text := strings.Join(header, "\n")
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "#", " ")), " ")

	if strings.Contains(text, "plain literal prefix") {
		t.Error(`header still claims every pattern is a "plain literal prefix"; the Telegram pattern starts with a bracket expression`)
	}
	for _, consumer := range []string{
		"scripts/check-secret-patterns.sh",
		"acceptance_evidence_redact.go",
		"internal/logging",
		"internal/alerts",
	} {
		if !strings.Contains(text, consumer) {
			t.Errorf("header does not list the consumer %q", consumer)
		}
	}
}

// opaqueSecret has no shape any pattern in patterns.txt knows.
const opaqueSecret = "zq-opaque-config-value-0042"

func TestRedact_RegisteredSecretValues(t *testing.T) {
	tests := []struct {
		name      string
		register  []string
		in        string
		want      string
		wantCount int
	}{
		{"unknown shape is masked", []string{opaqueSecret}, "key=" + opaqueSecret + " end", "key=" + Redacted + " end", 1},
		{"every occurrence", []string{opaqueSecret}, opaqueSecret + "," + opaqueSecret, Redacted + "," + Redacted, 1},
		{"short value ignored", []string{"short12"}, "a short12 b", "a short12 b", 0},
		{"unexpanded var ignored", []string{"${SOME_LONG_VARIABLE}"}, "x ${SOME_LONG_VARIABLE} y", "x ${SOME_LONG_VARIABLE} y", 0},
		{"longest first", []string{opaqueSecret, opaqueSecret + "-suffix"}, "v=" + opaqueSecret + "-suffix", "v=" + Redacted, 2},
		{"json escaped form", []string{`pa"ss\word-123`}, `{"v":"pa\"ss\\word-123"}`, `{"v":"` + Redacted + `"}`, 1},
		{"overlapping values leave no tail", []string{"abcdefgh-XYZ12345", "XYZ12345-ijklmnop"}, "v=abcdefgh-XYZ12345-ijklmnop;", "v=" + Redacted + ";", 2},
		{"overlap in either registration order", []string{"XYZ12345-ijklmnop", "abcdefgh-XYZ12345"}, "abcdefgh-XYZ12345-ijklmnop", Redacted, 2},
		{"contained value inside longer one", []string{"abcdefgh-XYZ12345", "XYZ12345"}, "abcdefgh-XYZ12345|XYZ12345", Redacted + "|" + Redacted, 2},
		{"self-overlapping occurrences merge", []string{"abababab"}, "x" + "abababababab" + "y", "x" + Redacted + "y", 1},
		{"query-escaped form", []string{"p@ss w/rd+1&x"}, "u=p%40ss+w%2Frd%2B1%26x", "u=" + Redacted, 1},
		{"path-escaped form", []string{"p@ss w/rd+1&x"}, "/p@ss%20w%2Frd+1&x", "/" + Redacted, 1},
		{"substring of marker ignored", []string{"redacted", "<redacted>"}, "a redacted b", "a redacted b", 0},
		{"shape still redacted", []string{opaqueSecret}, "ghp_" + repeat("a1B2c3", 6), Redacted, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ResetSecretValuesForTest()
			t.Cleanup(ResetSecretValuesForTest)
			RegisterSecretValues(tt.register...)
			if got := SecretValueCount(); got != tt.wantCount {
				t.Errorf("SecretValueCount() = %d, want %d", got, tt.wantCount)
			}
			if got := Redact(tt.in); got != tt.want {
				t.Errorf("Redact(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if got := string(RedactBytes([]byte(tt.in))); got != tt.want {
				t.Errorf("RedactBytes(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestFindMatches(t *testing.T) {
	ResetSecretValuesForTest()
	t.Cleanup(ResetSecretValuesForTest)
	RegisterSecretValues("hunter2-config-value")

	token := "ghp_" + repeat("a1B2c3", 6)
	tg := "123456789:AA" + repeat("a", 33)
	tests := []struct {
		name string
		in   string
		want []string // kinds, in match order
	}{
		{"clean", "nothing to see here", nil},
		{"pattern", "token=" + token + " end", []string{"ghp"}},
		{"classless pattern gets index kind", tg, []string{"pattern_" + "12"}},
		{"registered value", "x hunter2-config-value y", []string{KindConfiguredValue}},
		{"registered value twice", "hunter2-config-value hunter2-config-value", []string{KindConfiguredValue, KindConfiguredValue}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FindMatches([]byte(tt.in))
			if len(got) != len(tt.want) {
				t.Fatalf("got %d matches %+v, want %v", len(got), got, tt.want)
			}
			for i, m := range got {
				if m.Kind != tt.want[i] {
					t.Errorf("match %d kind = %q, want %q", i, m.Kind, tt.want[i])
				}
				if m.Start < 0 || m.End > len(tt.in) || m.Start >= m.End {
					t.Errorf("match %d bad range [%d,%d)", i, m.Start, m.End)
				}
			}
		})
	}
}

func TestRegisterRotatingSecretValue(t *testing.T) {
	const name = "token file"
	value := func(i int) string { return fmt.Sprintf("rot/value=%d-0042", i) }
	masked := func(s string) bool { return Redact("v="+s+";") == "v="+Redacted+";" }
	reset := func(t *testing.T) {
		ResetSecretValuesForTest()
		t.Cleanup(ResetSecretValuesForTest)
	}

	t.Run("the fifth value drops the first with its encoded forms", func(t *testing.T) {
		reset(t)
		for i := 1; i <= 4; i++ {
			RegisterRotatingSecretValue(name, value(i))
		}
		for i := 1; i <= 4; i++ {
			if !masked(value(i)) || !masked(url.QueryEscape(value(i))) {
				t.Errorf("value %d of 4 is not masked", i)
			}
		}
		RegisterRotatingSecretValue(name, value(5))
		if masked(value(1)) || masked(url.QueryEscape(value(1))) {
			t.Error("the first value is still held after the fifth")
		}
		for i := 2; i <= 5; i++ {
			if !masked(value(i)) || !masked(url.QueryEscape(value(i))) {
				t.Errorf("value %d is not masked after the fifth", i)
			}
		}
		if got := SecretValueCount(); got != 4 {
			t.Errorf("SecretValueCount() = %d, want 4", got)
		}
	})

	t.Run("the same value again drops nothing and becomes the newest", func(t *testing.T) {
		reset(t)
		for i := 1; i <= 4; i++ {
			RegisterRotatingSecretValue(name, value(i))
			RegisterRotatingSecretValue(name, value(i))
		}
		RegisterRotatingSecretValue(name, value(1))
		RegisterRotatingSecretValue(name, value(5))
		if !masked(value(1)) || masked(value(2)) {
			t.Error("want value 1 held and value 2, the oldest, dropped")
		}
	})

	for _, fixedFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("a fixed value stays masked, registered first: %v", fixedFirst), func(t *testing.T) {
			reset(t)
			if fixedFirst {
				RegisterSecretValues(value(1))
			}
			RegisterRotatingSecretValue(name, value(1))
			if !fixedFirst {
				RegisterSecretValues(value(1))
			}
			for i := 2; i <= 6; i++ {
				RegisterRotatingSecretValue(name, value(i))
			}
			if !masked(value(1)) || !masked(url.QueryEscape(value(1))) {
				t.Error("the fixed value is no longer masked")
			}
			if masked(value(2)) {
				t.Error("value 2 is not fixed and must be dropped")
			}
		})
	}

	t.Run("a value of another name stays masked", func(t *testing.T) {
		reset(t)
		RegisterRotatingSecretValue("other file", value(1))
		for i := 1; i <= 6; i++ {
			RegisterRotatingSecretValue(name, value(i))
		}
		if !masked(value(1)) {
			t.Error("the value of the other name is no longer masked")
		}
	})

	t.Run("a refused value drops nothing", func(t *testing.T) {
		reset(t)
		for i := 1; i <= 4; i++ {
			RegisterRotatingSecretValue(name, value(i))
		}
		for _, v := range []string{"", "short12", "${SOME_LONG_VARIABLE}", "redacted"} {
			RegisterRotatingSecretValue(name, v)
		}
		if !masked(value(1)) || SecretValueCount() != 4 {
			t.Errorf("a refused value dropped a held one, count = %d", SecretValueCount())
		}
	})
}
