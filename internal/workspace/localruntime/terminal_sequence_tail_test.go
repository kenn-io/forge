package localruntime

import (
	"testing"
	"unicode"

	"github.com/stretchr/testify/require"
)

func FuzzSessionTerminalReplay(f *testing.F) {
	// Each unit ends in ground state and every nonempty proper prefix
	// is incomplete. The generator thus knows the replay tail without
	// parsing any of the bytes it sends.
	units := func(r rune) []string {
		text := string(r)
		return []string{
			text, "\x1b(B", "\x1b[31m", "\u009b31m",
			"\x1b]0;" + text + "\x07", "\x1b]0;" + text + "\x1b\\",
			"\u009d0;" + text + "\u009c", "\x1bP" + text + "\x1b\\",
			"\u0090" + text + "\u009c", "\x1b_" + text + "\x1b\\",
			"\x1b[3\x071m", "\x1b[3\x7f1m", "\x1b[3\ufeff1m",
			"\x1b[3\xed\xa0\x801m", "\x1b]title\x18", "\x1bPdata\x1a",
		}
	}
	for i, unit := range units('€') {
		for cut := 1; cut <= len(unit); cut++ {
			f.Add([]byte{2, 0, byte(i)}, '€', []byte{1}, byte(cut))
		}
	}
	f.Add([]byte{0, 5, 3, 0}, '\U00010400', []byte{3, 5, 2}, byte(2))
	f.Add([]byte{5, 7}, 'x', []byte{4, 1}, byte(0))

	f.Fuzz(func(t *testing.T, choices []byte, r rune, widths []byte, split byte) {
		if len(choices) == 0 || len(widths) == 0 || !unicode.IsPrint(r) {
			return
		}
		pool := units(r)
		var output []byte
		var last string
		for _, choice := range choices {
			last = pool[int(choice)%len(pool)]
			output = append(output, last...)
			if len(output) > maxSessionOutputReplay {
				return
			}
		}
		cut := int(split) % (len(last) + 1)
		before := output[:len(output)-len(last)+cut]

		// On the alternate screen a new subscriber gets restored modes
		// and only the unfinished suffix, never earlier screen contents.
		const mode = "\x1b[?1000h"
		s := &session{subscribers: make(map[chan []byte]struct{})}
		s.broadcast([]byte(mode + "\x1b[?1049h"))
		for i := 0; len(before) > 0; i++ {
			n := min(len(before), max(1, int(widths[i%len(widths)])))
			s.broadcast(before[:n])
			before = before[n:]
		}

		if cut == 0 || cut == len(last) {
			checkTerminalReplay(t, s, mode, "")
		} else {
			checkTerminalReplay(t, s, mode+last[:cut], last[cut:])
		}
	})
}

func checkTerminalReplay(t *testing.T, s *session, replay, continuation string) {
	t.Helper()
	ch, cancel := s.subscribeWithReplayBoundary()
	defer cancel()

	require := require.New(t)
	require.NotEmpty(ch)
	require.Equal(replay, string(<-ch))
	if continuation != "" {
		require.Empty(ch, "replay boundary arrived before the continuation")
		s.broadcast([]byte(continuation))
		require.Len(ch, 2)
		require.Equal(continuation, string(<-ch))
	}
	require.Len(ch, 1)
	require.Nil(<-ch)
}
