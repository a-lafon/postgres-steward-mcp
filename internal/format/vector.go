package format

import "strings"

// SummarizeVector returns "[vector: <n> dims]" for the text form of a pgvector value, "[0.1,-0.2,3e-05]". ok is
// false when the text is not a well-formed one, so that the caller can keep the original text. The caller must
// already know the column is of pgvector's type: json and a user's range type render the same way.
func SummarizeVector(s string) (summary string, ok bool) {
	list, opened := strings.CutPrefix(s, "[")
	list, closed := strings.CutSuffix(list, "]")
	numeric := strings.TrimLeft(list, "0123456789+-.eE,") == ""
	if !opened || !closed || !numeric || strings.Contains(","+list+",", ",,") {
		return "", false
	}
	return "[vector: " + Count(strings.Count(list, ",")+1, "dim", "dims") + "]", true
}
