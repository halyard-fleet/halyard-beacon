package config

import (
	"fmt"
	"regexp"
	"strings"
)

// This file reads the small part of YAML that beacon.yaml needs: settings as
// "key: value", grouped by indentation, with comments and quoted values.
// Lists, values over several lines and the rest of YAML are refused with the
// line they are on, not read wrongly.
//
// It is here so that Beacon needs nothing beyond Go's standard library. If
// beacon.yaml outgrows it, replace read with a YAML library: nothing outside
// this file knows how the settings were read.

// setting is one value, with groups joined by dots: "cloud.url".
type setting struct {
	key, value string
	line       int
}

var keyRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func read(data []byte) ([]setting, error) {
	var (
		settings []setting
		seen     = map[string]bool{}
		// One entry per open group: how far it is indented and its key prefix.
		groups = []struct {
			indent int
			prefix string
		}{{0, ""}}
		// A key that had no value, and so has to be followed by a group.
		opened     string
		openedLine int
	)
	for i, line := range strings.Split(string(data), "\n") {
		n := i + 1
		line = strings.TrimRight(line, " \r")
		text := strings.TrimLeft(line, " ")
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if strings.HasPrefix(text, "\t") {
			return nil, fmt.Errorf("line %d: indent with spaces, not tabs", n)
		}
		if text == "---" && len(settings) == 0 && opened == "" {
			continue
		}
		if text == "-" || strings.HasPrefix(text, "- ") {
			return nil, fmt.Errorf("line %d: lists are not read here", n)
		}
		indent := len(line) - len(text)

		top := groups[len(groups)-1]
		if opened != "" {
			if indent <= top.indent {
				return nil, fmt.Errorf("line %d: %s has no value", openedLine, opened)
			}
			groups = append(groups, struct {
				indent int
				prefix string
			}{indent, top.prefix + opened + "."})
			opened = ""
		} else {
			for indent < groups[len(groups)-1].indent {
				groups = groups[:len(groups)-1]
			}
			if indent != groups[len(groups)-1].indent {
				return nil, fmt.Errorf("line %d: indented differently from the lines around it", n)
			}
		}
		top = groups[len(groups)-1]

		colon := strings.Index(text, ":")
		if colon < 0 || (colon+1 < len(text) && text[colon+1] != ' ') {
			return nil, fmt.Errorf("line %d: expected \"key: value\"", n)
		}
		key := text[:colon]
		if !keyRe.MatchString(key) {
			return nil, fmt.Errorf("line %d: %q is not a setting's name", n, key)
		}
		full := top.prefix + key
		if seen[full] {
			return nil, fmt.Errorf("line %d: %s is set twice", n, full)
		}
		seen[full] = true

		rest := strings.TrimSpace(text[colon+1:])
		if rest == "" || strings.HasPrefix(rest, "#") {
			opened, openedLine = key, n
			continue
		}
		value, err := scalar(rest)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		settings = append(settings, setting{full, value, n})
	}
	if opened != "" {
		return nil, fmt.Errorf("line %d: %s has no value", openedLine, opened)
	}
	return settings, nil
}

// scalar reads one value: plain, or in single or double quotes.
func scalar(text string) (string, error) {
	switch text[0] {
	case '"':
		var value strings.Builder
		for i := 1; i < len(text); i++ {
			switch {
			case text[i] == '\\' && i+1 < len(text) && (text[i+1] == '"' || text[i+1] == '\\'):
				i++
				value.WriteByte(text[i])
			case text[i] == '\\':
				return "", fmt.Errorf(`in double quotes only \" and \\ are read; use single quotes for the rest`)
			case text[i] == '"':
				return value.String(), afterValue(text[i+1:])
			default:
				value.WriteByte(text[i])
			}
		}
		return "", fmt.Errorf("the double quote is not closed")
	case '\'':
		var value strings.Builder
		for i := 1; i < len(text); i++ {
			switch {
			case text[i] == '\'' && i+1 < len(text) && text[i+1] == '\'':
				i++
				value.WriteByte('\'')
			case text[i] == '\'':
				return value.String(), afterValue(text[i+1:])
			default:
				value.WriteByte(text[i])
			}
		}
		return "", fmt.Errorf("the single quote is not closed")
	}
	if strings.ContainsRune("[{|>&*!%@`", rune(text[0])) {
		return "", fmt.Errorf("a value starting with %q is not read here; put it in quotes if it is plain text", text[:1])
	}
	if comment := strings.Index(text, " #"); comment >= 0 {
		text = strings.TrimSpace(text[:comment])
	}
	return text, nil
}

// afterValue checks that nothing but a comment follows a quoted value.
func afterValue(rest string) error {
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.HasPrefix(rest, "#") {
		return nil
	}
	return fmt.Errorf("unexpected text after the closing quote: %q", rest)
}
