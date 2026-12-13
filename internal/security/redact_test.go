package security

import "testing"

func TestRedactShapes(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"aws key id", "key AKIAIOSFODNN7EXAMPLE here", "key [REDACTED] here"},
		{"aws session key id", "ASIAABCDEFGHIJKLMNOP", "[REDACTED]"},
		{"slack", "token xoxb-123456789012-abcdef", "token [REDACTED]"},
		{"jwt", "auth eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
			"auth [REDACTED]"},
		{"env assignment", "DB_PASSWORD=hunter22 then", "DB_PASSWORD=[REDACTED] then"},
		{"yaml quoted", `api_key: "abcd1234efgh"`, `api_key: "[REDACTED]"`},
		{"secret with spaces", "CLIENT_SECRET = s3cr3tvalue", "CLIENT_SECRET = [REDACTED]"},
		{"access key", "aws_secret_access_key=wJalrXUtnFEMI/K7MDENG", "aws_secret_access_key=[REDACTED]"},
		{"url credentials", "postgres://app:pa55word@db:5432/x", "postgres://[REDACTED]@db:5432/x"},

		// Must stay as they are.
		{"password in prose", "the password field is required", "the password field is required"},
		{"empty token value", "TOKEN=\nnext line", "TOKEN=\nnext line"},
		{"short value", "TOKEN=abc", "TOKEN=abc"},
		{"token counts", "max_tokens: 4096, input_tokens=1200", "max_tokens: 4096, input_tokens=1200"},
		{"git sha", "commit 3c3e5204ea83740c972dce2eaa0e68b20b86acae", "commit 3c3e5204ea83740c972dce2eaa0e68b20b86acae"},
		{"uuid", "task 0000c11e-0000-4000-8000-000000000001", "task 0000c11e-0000-4000-8000-000000000001"},
		{"eyJ alone", "eyJhbGciOiJIUzI1NiJ9", "eyJhbGciOiJIUzI1NiJ9"},
		{"url without credentials", "https://github.com/a/b and ssh://git@host/x", "https://github.com/a/b and ssh://git@host/x"},
	}
	for _, c := range cases {
		if got := Redact(c.in); got != c.want {
			t.Errorf("%s: Redact(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}
