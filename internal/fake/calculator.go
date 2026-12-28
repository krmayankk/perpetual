package fake

import (
	"fmt"
	"os"
	"strings"

	"github.com/krmayankk/perpetual/internal/store"
)

// What the scripted team builds. It is a real calculator: the checks run it, and the first try at
// negative numbers has a real bug.
const calculator = `"""A calculator. Usage: python3 calc.py "2 + 3 * 4" """
import re
import sys


def number(tokens):
    token = tokens.pop(0)

    # Numbers are all it knows so far.

    value = float(token)

    return value


def product(tokens):
    value = number(tokens)
    while tokens and tokens[0] in "*/":
        if tokens.pop(0) == "*":
            value *= number(tokens)
        else:
            value /= number(tokens)
    return value


def total(tokens):
    value = product(tokens)
    while tokens and tokens[0] in "+-":
        if tokens.pop(0) == "+":
            value += product(tokens)
        else:
            value -= product(tokens)
    return value


def main(text):
    tokens = re.findall(r"[0-9.]+|\S", text)
    print(f"{total(tokens):g}")


main(sys.argv[1])
`

func gives(sum, result string) store.Command {
	return store.Command{Name: sum + " gives " + result, Run: fmt.Sprintf(`python3 calc.py '%s' | tee /dev/stderr | grep -qxF -e '%s'`, sum, result)}
}

var plan = []store.Draft{
	{Key: "sums", Title: "Read a sum and work it out", Plain: "You can type a sum such as 2 + 3 * 4 and get the answer.", Proof: "2 + 3 * 4 gives 14",
		Checks: []store.Command{gives("2 + 3 * 4", "14"), gives("7 / 2 - 1", "2.5")}},
	{Key: "brackets", Title: "Handle brackets", Plain: "You can use brackets to say what comes first.", Proof: "(2 + 3) * 4 gives 20", After: []string{"sums"},
		Checks: []store.Command{gives("(2 + 3) * 4", "20"), gives("2 * (1 + (4 - 2))", "6")}},
	{Key: "negatives", Title: "Handle negative numbers", Plain: "You can use numbers below zero.", Proof: "-5 + 2 gives -3, and 2 * -3 gives -6", After: []string{"sums"},
		Checks: []store.Command{gives("-5 + 2", "-3"), gives("2 * -3", "-6")}},
	{Key: "errors", Title: "Explain bad input", Plain: "If you mistype a sum, it tells you so instead of crashing.", Proof: "2 + gives a clear message, not a crash", After: []string{"brackets", "negatives"},
		Checks: []store.Command{gives("(2 + -3) * 4", "-4"),
			{Name: "2 + gives a clear message", Run: `out=$(python3 calc.py '2 +' 2>&1); code=$?; echo "$out"; test $code -eq 2 && test "$out" = "That is not a sum I can read."`}}},
}

// edit is one change to calc.py: the text after, for the text before.
type edit struct{ before, after string }

type step struct {
	says          []string
	edits         []edit
	changed, risk string
}

var work = map[string]step{
	plan[0].Title: {[]string{"Splitting the text into numbers and signs", "Making * and / go before + and -"}, nil,
		"Added the calculator, in calc.py", "Brackets are not handled yet"},
	plan[1].Title: {[]string{"Treating a bracket as a sum inside a sum", "Trying brackets inside brackets"}, []edit{{
		"    # Numbers are all it knows so far.\n", "    if token == \"(\":\n        value = total(tokens)\n        tokens.pop(0)\n        return value\n"}},
		"The calculator accepts brackets", "A missing bracket gives a confusing error"},
	plan[2].Title: {[]string{"Allowing a minus sign at the start of a sum"}, []edit{{
		"def total(tokens):\n", "def total(tokens):\n    if tokens[0] == \"-\":\n        tokens.insert(0, \"0\")\n"}},
		"A sum may start with a minus sign", "I did not try a minus sign after * or /"},
	plan[3].Title: {[]string{"Collecting ways to get it wrong", "Writing a message"}, []edit{{
		"    print(f\"{total(tokens):g}\")\n", "    try:\n        value = total(tokens)\n        if tokens:\n            raise ValueError\n    except (ValueError, IndexError, ZeroDivisionError):\n        print(\"That is not a sum I can read.\")\n        sys.exit(2)\n    print(f\"{value:g}\")\n"}},
		"Bad input gets a message", "The message does not say where it went wrong"},
}

var fixes = map[string]step{
	plan[2].Title: {[]string{"Allowing a minus sign wherever a number can start"}, []edit{{
		"    value = float(token)\n", "    if token == \"-\":\n        return -number(tokens)\n    value = float(token)\n"}},
		"A minus sign now works before any number", "None that I know of"},
}

// Build does one task of the plan in the current folder.
func Build(task string, again bool) error {
	s, ok := work[task]
	if !ok {
		return fmt.Errorf("the script has nothing for %q", task)
	}
	if fix, known := fixes[task]; again && known {
		s = fix
	}
	return s.build()
}

// build makes the step's changes to calc.py in the current folder.
func (s step) build() error {
	text := calculator
	if len(s.edits) > 0 {
		raw, err := os.ReadFile("calc.py")
		if err != nil {
			return err
		}
		text = string(raw)
	}
	for _, e := range s.edits {
		if strings.Contains(text, e.after) {
			continue // from an earlier try
		}
		if !strings.Contains(text, e.before) {
			return fmt.Errorf("the script expected this in calc.py: %q", e.before)
		}
		text = strings.Replace(text, e.before, e.after, 1)
	}
	return os.WriteFile("calc.py", []byte(text), 0o644)
}

var about = &store.About{Name: "A small calculator", What: "A program that works out a sum you type.",
	Helps: "It saves you from working out brackets and the order of a long sum yourself.",
	Story: "You type (2 + 3) * 4 and it answers 20.", Try: "Open a terminal in the project and run: python3 calc.py \"(2 + 3) * 4\""}
