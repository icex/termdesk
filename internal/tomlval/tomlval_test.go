package tomlval

import (
	"slices"
	"testing"
)

func TestUnquote(t *testing.T) {
	for in, want := range map[string]string{
		``:                         "",
		`true`:                     "true",
		`40 # percent`:             "40",
		"40\t# percent":            "40",
		"40 # a\t# b":              "40",
		`#282C34`:                  "#282C34",
		`"modern"   # see "View"`:  "modern",
		`" # "`:                    " # ",
		`'a "b" \n' # literal`:     `a "b" \n`,
		`"say \"hi\""`:             `say "hi"`,
		`"echo "a" b"`:             `echo "a" b`,
		`"tr '\n' \\"`:             `tr '\n' \`,
		`"\"`:                      `\`,
		`"open`:                    "open",
		`'my prog' arg`:            `'my prog' arg`,
		`"\uf120 \U000f0027 \u12"`: "\uf120 \U000f0027 \\u12",
		`"\ud800 C:\Users"`:        `\ud800 C:\Users`,
		`"\\uf120"`:                `\uf120`,
	} {
		if got := Unquote(in); got != want {
			t.Errorf("Unquote(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestStrings(t *testing.T) {
	for in, want := range map[string][]string{
		``:                                nil,
		`[]`:                              nil,
		`[ ] # none`:                      nil,
		`["a, b", "c]" , 'd"'] # ["x"]`:   {"a, b", "c]", `d"`},
		`["-c", "printf \"a\nb\"", "\\"]`: {"-c", `printf "a\nb"`, `\`},
		`["trailing comma", ""  ,]`:       {"trailing comma", ""},
		`[1, true]`:                       {"1", "true"},
		`["no", "end"`:                    {"no", "end"},
		`"one" # string`:                  {"one"},
	} {
		if got := Strings(in); !slices.Equal(got, want) {
			t.Errorf("Strings(%s) = %q, want %q", in, got, want)
		}
	}
}

func FuzzQuote(f *testing.F) {
	for _, s := range []string{"", `\`, `"`, `\"`, `\\" # x`, "a\nb\x00\x7f", "\U000f0027", "caf\xe9", `\u0041`, "[]', #"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		q := Quote(s)
		if got := Unquote(q + " # note"); got != s {
			t.Errorf("%q came back as %q", s, got)
		}
		if got := Strings("[" + q + ", " + q + "]"); !slices.Equal(got, []string{s, s}) {
			t.Errorf("%q came back from a list as %q", s, got)
		}
	})
}
