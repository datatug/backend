package facade4datatug

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/datatug/datatug-core/pkg/datatug"
)

// SyncProjectFileEnvironmentsSummary rebuilds the "environments" summary of
// a project file body (datatug/datatug-cli#659), changing only that member's
// bytes. It is datatug.SyncProjectFileJSONEnvironments for the project files
// hosted writes must carry opaquely: it decodes only environmentOrder and
// environments, so a member core cannot decode (e.g. a future dataModels
// version) neither blocks the write nor changes. The summary itself is core's
// datatug.EnvironmentsSummary. It returns body unchanged, and false, when the
// summary is already in sync.
func SyncProjectFileEnvironmentsSummary(body []byte, environments datatug.Environments) ([]byte, bool, error) {
	var file struct {
		EnvironmentOrder []string        `json:"environmentOrder"`
		Environments     json.RawMessage `json:"environments"`
	}
	if err := json.Unmarshal(body, &file); err != nil {
		return nil, false, err
	}
	summary, err := datatug.EnvironmentsSummary(environments, file.EnvironmentOrder)
	if err != nil {
		return nil, false, err
	}
	if summary == nil {
		if file.Environments == nil {
			return body, false, nil
		}
		return RemoveProjectFileMember(body, "environments"), true, nil
	}
	want, _ := json.Marshal(summary) // briefs hold only strings
	var current bytes.Buffer
	if json.Compact(&current, file.Environments) == nil && bytes.Equal(current.Bytes(), want) {
		return body, false, nil
	}
	return SetProjectFileMember(body, "environments", want), true, nil
}

type projectFileMember struct {
	name                           string
	keyStart, valueStart, valueEnd int
}

// scanProjectFileMembers locates the top-level members of body, a JSON object
// the caller has decoded, and the indentation of its members ("" if compact).
func scanProjectFileMembers(body []byte) (open int, indent string, members []projectFileMember) {
	dec := json.NewDecoder(bytes.NewReader(body))
	_, _ = dec.Token() // '{'
	open = int(dec.InputOffset())
	if ws := body[open : len(body)-len(bytes.TrimLeft(body[open:], " \t\r\n"))]; bytes.Contains(ws, []byte("\n")) {
		indent = string(ws[bytes.LastIndexByte(ws, '\n')+1:])
	}
	for pos := open; dec.More(); {
		key, _ := dec.Token() // a member name
		var raw json.RawMessage
		_ = dec.Decode(&raw) // its value, verbatim
		end := int(dec.InputOffset())
		name, _ := key.(string)
		members = append(members, projectFileMember{name: name, keyStart: pos + bytes.IndexByte(body[pos:], '"'), valueStart: end - len(raw), valueEnd: end})
		pos = end
	}
	return open, indent, members
}

func findProjectFileMember(members []projectFileMember, name string) int {
	for i, m := range members {
		if strings.EqualFold(m.name, name) {
			return i
		}
	}
	return -1
}

func splice(body []byte, start, end int, with []byte) []byte {
	return append(append(append([]byte{}, body[:start]...), with...), body[end:]...)
}

// SetProjectFileMember sets the top-level member name of body, a JSON object,
// to value, valid JSON. Only that member's value bytes change, laid out in the
// file's own indentation; an absent member is appended after the last one.
func SetProjectFileMember(body []byte, name string, value []byte) []byte {
	open, indent, members := scanProjectFileMembers(body)
	var encoded bytes.Buffer
	if indent == "" {
		_ = json.Compact(&encoded, value)
	} else {
		_ = json.Indent(&encoded, value, indent, indent)
	}
	if i := findProjectFileMember(members, name); i >= 0 {
		return splice(body, members[i].valueStart, members[i].valueEnd, encoded.Bytes())
	}
	member, _ := json.Marshal(name)
	if indent == "" {
		member = append(member, ':')
	} else {
		member = append(append([]byte("\n"+indent), member...), ':', ' ')
	}
	member = append(member, encoded.Bytes()...)
	if len(members) == 0 {
		return splice(body, open, open, member)
	}
	last := members[len(members)-1].valueEnd
	return splice(body, last, last, append([]byte{','}, member...))
}

// RemoveProjectFileMember takes the top-level member name out of body, a JSON
// object, with the separator that joined it; every other byte is kept.
func RemoveProjectFileMember(body []byte, name string) []byte {
	open, _, members := scanProjectFileMembers(body)
	i := findProjectFileMember(members, name)
	switch {
	case i < 0:
		return body
	case i > 0: // with the separator after the previous member
		return splice(body, members[i-1].valueEnd, members[i].valueEnd, nil)
	case len(members) > 1: // the first one, with the separator after it
		return splice(body, members[0].keyStart, members[1].keyStart, nil)
	default: // the only one, with the whitespace before it
		return splice(body, open, members[0].valueEnd, nil)
	}
}
