package main

import "testing"

func TestRunDispatch(t *testing.T) {
	cases := []struct {
		args []string
		want int
	}{
		{nil, 2},                                  // no command: usage
		{[]string{"version"}, 0},                  // CLI
		{[]string{"help"}, 0},                     // CLI
		{[]string{"no-such-command"}, 2},          // CLI usage error
		{[]string{"daemon", "--no-such-flag"}, 2}, // daemon flag error
	}
	for _, c := range cases {
		if got := run(c.args); got != c.want {
			t.Errorf("run(%v) = %d, want %d", c.args, got, c.want)
		}
	}
}
