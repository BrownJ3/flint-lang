package main

import (
	"strings"
	"testing"
)

// tests/text.test.js runs the same calls on the browser runtime.
func TestNumbersMatchTheBrowserRuntime(t *testing.T) {
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			workers := checkFixture(t, "numbers", `to_float(to_long(2)) == 2.0`, memory)
			for _, test := range []struct{ call, args, want string }{
				{"long_plus", "9007199254740991 1", "smallest Long"},
				{"long_times", "3000000000 -4000000000", "smallest Long"},
				{"plus", "500000000000 0.0001", "smallest Decimal"},
				{"times", "1000000 1000000", "smallest Decimal"},
				{"over", "500000000000 0.0001", "smallest Decimal"},
				{"over", "1 0", "divide by zero"},
				{"long_math", "1 0", "divide by zero"},
				{"narrow", "3000000000", "smallest Int"},
				{"from_float", "1e15", "smallest Decimal"},
				{"plus", "0.00001 0", "Expected Decimal"},
				{"long_plus", "9007199254740992 0", "Expected Long"},
			} {
				reply, err := workers.call(t.Context(), test.call, raw(strings.Fields(test.args)...))
				if got := string(reply.Result); err != nil && !strings.Contains(err.Error(), test.want) || err == nil && (reply.Status == 200 || !strings.Contains(got, test.want)) {
					t.Errorf("%s(%s) returned %v, %s", test.call, test.args, err, got)
				}
			}
		})
	}
}
