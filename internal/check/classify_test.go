package check

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		raw   string
		kind  string // "" = not a check
		check string
		clean bool
	}{
		// Clean: the exit status is the check's.
		{`go test ./...`, KindTest, "go test ./...", true},
		{`cd "/abs/Craft Anything/app" && go test ./...`, KindTest, "go test ./...", true},
		{"cd x\ngo test ./...", KindTest, "go test ./...", true},
		{`cd api && go test ./...`, KindTest, "go test ./...", true},
		{`(cd /w && go test ./utils)`, KindTest, "go test ./utils", true},
		{`go build ./...`, KindBuild, "go build ./...", true},
		{`go vet ./...`, KindLint, "go vet ./...", true},
		{`go test -mod=readonly -count=1 ./utils`, KindTest, "go test -mod=readonly -count=1 ./utils", true},
		{`go test ./... 2>&1`, KindTest, "go test ./...", true},
		{`go test ./... > out.txt`, KindTest, "go test ./...", true},
		// The form the task prompt recommends for long output.
		{`go test ./... > /tmp/x.log 2>&1`, KindTest, "go test ./...", true},
		{`GOFLAGS=-mod=mod go test ./utils`, KindTest, "go test ./utils", true},
		{`time go test ./...`, KindTest, "go test ./...", true},
		{`npm test`, KindTest, "npm test", true},
		{`npm run build`, KindBuild, "npm run build", true},
		{`pnpm run lint`, KindLint, "pnpm run lint", true},
		{`yarn test`, KindTest, "yarn test", true},
		{`make test`, KindTest, "make test", true},
		{`pytest -q tests/`, KindTest, "pytest -q tests/", true},
		{`python3 -m pytest`, KindTest, "python3 -m pytest", true},
		{`cargo build --release`, KindBuild, "cargo build --release", true},
		{`mvn -q verify`, KindTest, "mvn -q verify", true},
		{`mvn package`, KindBuild, "mvn package", true},
		{`./gradlew test`, KindTest, "./gradlew test", true},
		{`npx tsc --noEmit`, KindBuild, "tsc --noEmit", true},
		{`pnpm exec tsc`, KindBuild, "tsc", true},
		{`golangci-lint run`, KindLint, "golangci-lint run", true},
		{`sh -c 'go test ./...'`, KindTest, "go test ./...", true},
		{`bash -lc "cd /w && go build ./..."`, KindBuild, "go build ./...", true},
		{`go test -run 'TestA|TestB' ./...`, KindTest, "go test -run 'TestA|TestB' ./...", true},

		// Unknown: the exit status is not (only) the check's.
		{`go test ./... 2>&1 | tail -5`, KindTest, "go test ./...", false},
		{`go test ./... | grep FAIL`, KindTest, "go test ./...", false},
		{`npm test 2>&1 | grep -B5 -A25 "^not ok" | head -60`, KindTest, "npm test", false},
		{`go test ./... || true`, KindTest, "go test ./...", false},
		{`go test ./...; echo done`, KindTest, "go test ./...", false},
		{`go build ./... ; echo done`, KindBuild, "go build ./...", false},
		{`go vet ./... && git diff --check`, KindLint, "go vet ./...", false},
		{`go vet && go test && go build`, KindBuild, "go build", false},
		{`while :; do go test ./...; done`, KindTest, "go test ./...", false},
		{`if true; then go test ./...; fi`, KindTest, "go test ./...", false},
		{`! go test ./...`, KindTest, "go test ./...", false},
		{`go test ./... &`, KindTest, "go test ./...", false},
		{`(go build ./... 2>&1 | tail -3; echo x)`, KindBuild, "go build ./...", false},
		{`(go test ./...) | tail`, KindTest, "go test ./...", false},
		{`sh -c 'go test ./... | tail -3'`, KindTest, "go test ./...", false},
		{`git status && go test ./...`, KindTest, "go test ./...", false},
		{`cd … && go test ./cmd/server/ 2>&1 | tail -5; git stash -q -- go.mod && (go build ./... 2>&1 | tail -3; echo "build w/o go.mod change rc=$?"); git stash pop -q; go vet ./cmd/server/ 2>&1 | tail -3`,
			KindLint, "go vet ./cmd/server/", false},
		{"python3 - <<'EOF'\nopen(p,'w').write(s)\nEOF\nnpm test 2>&1 | grep -E \"^ℹ (tests|pass|fail)\"", KindTest, "npm test", false},

		// An operator before a newline still joins the next line.
		{"cd x ||\n go test ./...", KindTest, "go test ./...", false},
		{"cd x &&\n go test ./...", KindTest, "go test ./...", true},
		{"go test ./... |\n tail -3", KindTest, "go test ./...", false},
		// "<<" inside quotes is not a heredoc: later lines stay commands.
		{"cd x && go test ./... -run 'a<<b'\nrm -rf tmp", KindTest, "go test ./... -run 'a<<b'", false},
		{"echo \"<<X\"\ngo test ./...", KindTest, "go test ./...", false},
		// Heredoc delimiter: indented only with <<-; quoted delimiters.
		{"cat > f <<EOF\n  EOF\ngo test ./...\nEOF", "", "", false},
		{"cat > f <<'EOF'\ngo test ./...\nEOF\ngo vet ./...", KindLint, "go vet ./...", false},
		// A command substitution in an assignment takes that command's status.
		{`X=$(false) && go test ./...`, KindTest, "go test ./...", false},
		{"ver=`git rev-parse HEAD` && go test ./...", KindTest, "go test ./...", false},
		{`X=$(false) go test ./...`, KindTest, "go test ./...", true}, // the command's own status
		// mvn/gradle: the last known goal decides; an excluded task is not a goal.
		{`gradle -x test build`, KindBuild, "gradle -x test build", true},
		{`mvn clean install`, KindBuild, "mvn clean install", true},
		{`./gradlew clean test`, KindTest, "./gradlew clean test", true},

		// Not a check.
		{`ls -la`, "", "", false},
		{`git status`, "", "", false},
		{`grep -rn "go test" .`, "", "", false},
		{`echo "go test ./..."`, "", "", false},
		{"cat > notes.md <<EOF\ngo test ./...\nEOF", "", "", false},
		{"cat <<-'END'\n\tgo build ./...\n\tEND", "", "", false},
		{`go run ./cmd/hostd`, "", "", false},
		{`npm install`, "", "", false},
		{`make clean`, "", "", false},
		{`out=$(go test ./...)`, "", "", false},
		{`# go test ./...`, "", "", false},
	}
	for _, c := range cases {
		m, ok := Classify(c.raw)
		if c.kind == "" {
			if ok {
				t.Errorf("%q: got %+v, want no check", c.raw, m)
			}
			continue
		}
		if !ok || m.Kind != c.kind || m.Check != c.check || m.Clean != c.clean {
			t.Errorf("%q:\n got  %+v (ok=%v)\n want {Kind:%s Check:%s Clean:%v}", c.raw, m, ok, c.kind, c.check, c.clean)
		}
	}
}

func TestClassifyAfterCd(t *testing.T) {
	for raw, want := range map[string]bool{`cd /x && go test ./...`: true, "cd x\ngo test": true, `go test ./...`: false, `X=1 && go test`: false} {
		if m, _ := Classify(raw); m.AfterCd != want {
			t.Errorf("%q: AfterCd = %v, want %v", raw, m.AfterCd, want)
		}
	}
}

func TestClassifyNeverKeepsEnvValues(t *testing.T) {
	m, ok := Classify(`PGPASSWORD=s3cr3t DATABASE_URL=postgres://app:s3cr3t@db/app go test ./...`)
	if !ok || m.Check != "go test ./..." || strings.Contains(m.Check, "s3cr3t") {
		t.Fatalf("got %+v", m)
	}
	m, _ = Classify(`env API_KEY=abc123 go test ./...`)
	if m.Check != "go test ./..." {
		t.Fatalf("env prefix kept: %+v", m)
	}
	// Secret-named key=value arguments are masked too.
	for raw, want := range map[string]string{
		`make test DB_PASSWORD=hunter2`:                       "make test DB_PASSWORD=[REDACTED]",
		`npm test -- --password=hunter2`:                      "npm test -- --password=[REDACTED]",
		`go test -ldflags "-X main.password=hunter2" ./...`:   "go test -ldflags '-X main.password=[REDACTED]' ./...",
		`go test -run=TestTokenizer -count=1 ./...`:           "go test -run=TestTokenizer -count=1 ./...",
		`go test -tags=integration -coverprofile=c.out ./...`: "go test -tags=integration -coverprofile=c.out ./...",
	} {
		if m, _ := Classify(raw); m.Check != want {
			t.Errorf("%q: check %q, want %q", raw, m.Check, want)
		}
	}
	if m, _ := Classify("go test \xff\xfe ./..."); !utf8.ValidString(m.Check) {
		t.Errorf("invalid UTF-8 kept: %q", m.Check)
	}
}

func TestClassifyRedactsAndCaps(t *testing.T) {
	m, _ := Classify(`go test -ldflags "-X main.key=sk-` + strings.Repeat("A", 30) + `" ./...`)
	if strings.Contains(m.Check, "AAAAAAAAAAAAAAAA") || !strings.Contains(m.Check, "[REDACTED]") {
		t.Fatalf("secret kept: %q", m.Check)
	}
	m, _ = Classify(`go test ` + strings.Repeat("./pkg ", 100))
	if n := len([]rune(m.Check)); n != maxCheckRunes {
		t.Fatalf("check is %d runes, want %d", n, maxCheckRunes)
	}
}
