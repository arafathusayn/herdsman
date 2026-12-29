package otlplogs

import (
	"bytes"
	"encoding/json"
)

// The functions here walk through a text in the memory that it already has. A body can have
// 8 MiB, and a reader of JSON would copy it again for each level that it is nested. The text
// is JSON: json.Valid has said so, or they would not find an end.

// item gives the value that comes after space, and what comes after the value.
func item(text []byte) (value, rest []byte) {
	text = space(text)
	end := 1
	switch text[0] {
	case '"':
		end = quoted(text)
	case '{', '[':
		for deep := 1; deep > 0; end++ {
			switch text[end] {
			case '"':
				end += quoted(text[end:]) - 1
			case '{', '[':
				deep++
			case '}', ']':
				deep--
			}
		}
	default: // a number or a word
		if end = bytes.IndexAny(text, " \t\r\n,:]}"); end < 0 {
			end = len(text)
		}
	}
	return text[:end], text[end:]
}

func space(text []byte) []byte { return bytes.TrimLeft(text, " \t\r\n") }

// quoted is the length of the string at the start of a text.
func quoted(text []byte) int {
	i := 1
	for ; text[i] != '"'; i++ {
		if text[i] == '\\' {
			i++
		}
	}
	return i + 1
}

func isNull(value []byte) bool { return len(value) == 0 || value[0] == 'n' }

// items gives each item of an array to take, and says whether it is one. Null and a value
// that is missing are empty. An error of take ends it.
func items(value []byte, take func(item []byte) error) error {
	if isNull(value) {
		return nil
	}
	if value[0] != '[' {
		return ErrFormat
	}
	for rest := space(value[1:]); rest[0] != ']'; {
		var one []byte
		one, rest = item(rest)
		if err := take(one); err != nil {
			return err
		}
		if rest = space(rest); rest[0] == ',' {
			rest = rest[1:]
		}
	}
	return nil
}

// member finds the value of a key in an object, the last one if there are more. It is empty
// when there is none, and also in null.
func member(value []byte, key string) (found []byte, err error) {
	if isNull(value) {
		return nil, nil
	}
	if value[0] != '{' {
		return nil, ErrFormat
	}
	for rest := space(value[1:]); rest[0] != '}'; {
		var name, one []byte
		name, rest = item(rest)
		one, rest = item(space(rest)[1:]) // after the colon
		if is(name, key) {
			found = one
		}
		if rest = space(rest); rest[0] == ',' {
			rest = space(rest[1:])
		}
	}
	return found, nil
}

// is says whether a string in JSON has this text.
func is(quoted []byte, text string) bool {
	if bytes.IndexByte(quoted, '\\') < 0 {
		return string(quoted[1:len(quoted)-1]) == text
	}
	if len(quoted) > 6*len(text)+2 {
		return false // A letter has at most six bytes.
	}
	var read string
	return json.Unmarshal(quoted, &read) == nil && read == text
}
