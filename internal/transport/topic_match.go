package transport

import (
	"runtime"
	"strings"
)

// topicMatch mirrors Python fnmatch.fnmatch, which calls os.path.normcase:
// case-insensitive on Windows, case-sensitive elsewhere. It supports * ? and
// [seq] / [!seq]. path.Match is not used because its * does not cross '/'.
func topicMatch(pattern, topic string) bool {
	if runtime.GOOS == "windows" {
		pattern = strings.ToLower(pattern)
		topic = strings.ToLower(topic)
	}
	p := []rune(pattern)
	t := []rune(topic)
	memo := make([][]int8, len(p)+1)
	for i := range memo {
		memo[i] = make([]int8, len(t)+1)
	}
	var match func(i, j int) bool
	match = func(i, j int) bool {
		if memo[i][j] != 0 {
			return memo[i][j] == 1
		}
		var result bool
		switch {
		case i == len(p) && j == len(t):
			result = true
		case i == len(p):
			result = false
		case p[i] == '*':
			result = match(i+1, j) || (j < len(t) && match(i, j+1))
		case j == len(t):
			result = false
		case p[i] == '?':
			result = match(i+1, j+1)
		case p[i] == '[':
			ok, consumed := matchClass(p[i:], t[j])
			if consumed == 0 || !ok {
				result = false
			} else {
				result = match(i+consumed, j+1)
			}
		default:
			result = p[i] == t[j] && match(i+1, j+1)
		}
		if result {
			memo[i][j] = 1
		} else {
			memo[i][j] = -1
		}
		return result
	}
	return match(0, 0)
}

// matchClass checks the bracket expression at class[0] ('[') against ch.
// It returns (matched, indexAfterClass) where indexAfterClass is in the
// caller's pattern slice coordinates (next index after ']').
func matchClass(class []rune, ch rune) (bool, int) {
	if len(class) < 2 {
		return false, 0
	}
	i := 1
	neg := false
	if i < len(class) && (class[i] == '!' || class[i] == '^') {
		neg = true
		i++
	}
	matched := false
	for i < len(class) && class[i] != ']' {
		if i+2 < len(class) && class[i+1] == '-' && class[i+2] != ']' {
			if ch >= class[i] && ch <= class[i+2] {
				matched = true
			}
			i += 3
		} else {
			if ch == class[i] {
				matched = true
			}
			i++
		}
	}
	if i >= len(class) { // unterminated '[' behaves as a literal in fnmatch
		return false, 0
	}
	next := i + 1 // skip ']'
	if neg {
		matched = !matched
	}
	return matched, next
}
