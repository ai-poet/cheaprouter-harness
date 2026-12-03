package process

import (
	"bytes"
	"sync"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// Gate both live delivery and retention at the process service's output sink.
// Separate stream state lets stdout and stderr drain concurrently.
func redactCommandOutput(emit func(protocol.ProcessOutputOutputStream, []byte), secrets [][]byte) (func(protocol.ProcessOutputOutputStream, []byte), func()) {
	type stream struct {
		mu sync.Mutex
		commandRedactor
	}
	stdout, stderr := stream{commandRedactor: commandRedactor{secrets: secrets}}, stream{commandRedactor: commandRedactor{secrets: secrets}}
	write := func(kind protocol.ProcessOutputOutputStream, chunk []byte, final bool) {
		target := &stdout
		if kind == protocol.ProcessOutputOutputStreamStderr {
			target = &stderr
		}
		target.mu.Lock()
		defer target.mu.Unlock()
		if data := target.write(chunk, final); len(data) > 0 {
			emit(kind, data)
		}
	}
	return func(kind protocol.ProcessOutputOutputStream, chunk []byte) {
			write(kind, chunk, false)
		}, func() {
			write(protocol.ProcessOutputOutputStreamStdout, nil, true)
			write(protocol.ProcessOutputOutputStreamStderr, nil, true)
		}
}

// Do not propagate a panic value from a hook with access to private settings.
func callBindingHook(hook func()) (err error) {
	defer func() {
		if recover() != nil {
			err = &protocol.Fault{Code: protocol.ErrorCodeOutcomeUnknown, Message: "command binding callback failed; side effects were not replayed"}
		}
	}()
	hook()
	return nil
}

// Each drain holds its own possible prefix so a split credential cannot enter
// a live update or the retained completion.
type commandRedactor struct {
	secrets [][]byte
	tail    []byte
}

func (r *commandRedactor) write(chunk []byte, final bool) []byte {
	if len(r.secrets) == 0 {
		return chunk
	}
	data := chunk
	if len(r.tail) > 0 {
		data = append(r.tail, chunk...)
	}
	var out []byte
	for len(data) > 0 {
		next := len(data)
		for _, secret := range r.secrets {
			if len(secret) > 0 {
				if i := bytes.IndexByte(data[:next], secret[0]); i >= 0 {
					next = i
				}
			}
		}
		out = append(out, data[:next]...)
		data = data[next:]
		if len(data) == 0 {
			break
		}
		matched := 0
		for _, secret := range r.secrets {
			// Prefer the longest match even when a shorter match already
			// ends within this chunk.
			if !final && len(data) < len(secret) && bytes.HasPrefix(secret, data) {
				r.tail = append(r.tail[:0], data...)
				return out
			}
			if len(secret) > matched && bytes.HasPrefix(data, secret) {
				matched = len(secret)
			}
		}
		if matched > 0 {
			out = append(out, "<redacted>"...)
			data = data[matched:]
		} else {
			out = append(out, data[0])
			data = data[1:]
		}
	}
	r.tail = nil
	return out
}
