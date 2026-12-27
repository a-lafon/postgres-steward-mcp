package format

import "strings"

// SummarizeTSVector returns "[tsvector: <n> lexemes]" for the text form of a tsvector ("[tsvector: 1 lexeme]" for
// one). Lexemes are single-quoted, a quote inside is doubled, a backslash escapes the next character, and each is
// optionally followed by ":positions"; entries are separated by spaces. ok is false when the text is not a
// well-formed tsvector, so that the caller can keep the original text.
func SummarizeTSVector(s string) (summary string, ok bool) {
	n := 0
	for s = strings.TrimLeft(s, " "); s != ""; s = strings.TrimLeft(s, " ") {
		end := lexemeEnd(s)
		if end < 0 || end < len(s) && s[end] != ':' && s[end] != ' ' {
			return "", false
		}
		n++
		_, s, _ = strings.Cut(s[end:], " ")
	}
	return "[tsvector: " + Count(n, "lexeme", "lexemes") + "]", true
}

// lexemeEnd returns the index after the closing quote of the lexeme that s starts with, or -1.
func lexemeEnd(s string) int {
	if s[0] != '\'' {
		return -1
	}
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\', s[i] == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++ // the next character belongs to the lexeme
		case s[i] == '\'':
			return i + 1
		}
	}
	return -1
}
