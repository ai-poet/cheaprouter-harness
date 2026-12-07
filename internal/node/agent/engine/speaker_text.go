package engine

import "strings"

const speakerTag = "[Speaker:"

// Each text block in a named reply may echo a speaker tag. The captured run,
// not model text, owns attribution. Hold only a possible leading tag.
type speakerText struct {
	pending string
	tag     bool
	done    bool
}

func (s *speakerText) push(delta string) string {
	if s.done || delta == "" {
		return delta
	}
	b := s.pending + delta
	s.pending = ""
	if !s.tag {
		trimmed := strings.TrimLeft(b, " \t\r\n")
		switch {
		case len(b)-len(trimmed) > 16:
		case strings.HasPrefix(speakerTag, trimmed) && len(trimmed) < len(speakerTag):
			s.pending = b
			return ""
		case strings.HasPrefix(trimmed, speakerTag):
			name := trimmed[len(speakerTag):]
			end := strings.IndexByte(name, ']')
			if end < 0 && len(name) <= 120 && !strings.ContainsAny(name, "\r\n") {
				s.pending = b
				return ""
			}
			if end > 0 && end <= 120 && !strings.ContainsAny(name[:end], "\r\n") {
				s.tag = true
				b = name[end+1:]
			}
		}
	}
	if s.tag {
		b = strings.TrimLeft(b, " \t")
		if b == "" || b == "\r" {
			s.pending = b
			return ""
		}
		if strings.HasPrefix(b, "\r\n") {
			b = b[2:]
		} else {
			b = strings.TrimPrefix(b, "\n")
		}
	}
	s.done = true
	return b
}

func (s *speakerText) flush() string {
	tail := s.pending
	s.pending, s.done = "", true
	return tail
}
