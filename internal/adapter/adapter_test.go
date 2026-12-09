package adapter

import (
	"reflect"
	"strings"
	"testing"
)

func TestAnalyzeClassification(t *testing.T) {
	cases := []struct {
		argv    []string
		mode    Mode
		maxJobs int
	}{
		{[]string{"/opt/homebrew/bin/gmake", "-j16", "all"}, ModeJobserver, 1},
		{[]string{"gmake", "--version"}, ModeBypass, 0},
		{[]string{"ninja", "-C", "build", "-j8"}, ModeJobserver, 1},
		{[]string{"cargo", "build", "--release"}, ModeJobserver, 1},
		{[]string{"cargo", "--version"}, ModeBypass, 0},
		{[]string{"cargo", "metadata"}, ModeBypass, 0},
		{[]string{"go", "test", "./..."}, ModeCapped, 0},
		{[]string{"go", "version"}, ModeBypass, 0},
		{[]string{"go", "env", "GOPATH"}, ModeBypass, 0},
		{[]string{"./gradlew", "test"}, ModeCapped, 0},
		{[]string{"mvn", "test"}, ModeCapped, 1},
		{[]string{"mvn", "-T", "1C", "test"}, ModeCapped, 0},
		{[]string{"pytest", "tests/"}, ModeCapped, 1},
		{[]string{"pytest", "-n", "auto", "tests/"}, ModeCapped, 0},
		{[]string{"pnpm", "install"}, ModeCapped, 2},
		{[]string{"pnpm", "-v"}, ModeBypass, 0},
	}
	for _, tc := range cases {
		p := Analyze(tc.argv)
		if p.Mode != tc.mode || p.MaxJobs != tc.maxJobs {
			t.Errorf("Analyze(%v) = (mode=%s maxJobs=%d), want (%s, %d)",
				tc.argv, p.Mode, p.MaxJobs, tc.mode, tc.maxJobs)
		}
	}
}

func TestApplyJobserverStripsJobs(t *testing.T) {
	p := Analyze([]string{"gmake", "-j16", "-j", "8", "--jobs=4", "all", "--", "-j9"})
	argv, env := Apply(p, []string{"gmake", "-j16", "-j", "8", "--jobs=4", "all", "--", "-j9"}, nil, Grant{FifoPath: "/tmp/f"}, false)
	want := []string{"gmake", "all", "--", "-j9"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv=%v want=%v", argv, want)
	}
	if mf := getEnv(env, "MAKEFLAGS"); !strings.Contains(mf, "--jobserver-auth=fifo:/tmp/f") {
		t.Fatalf("MAKEFLAGS=%q", mf)
	}
}

func TestApplyGoInjectsAndReplacesP(t *testing.T) {
	in := []string{"go", "test", "-p", "16", "-v", "./...", "--", "-p", "keep"}
	p := Analyze(in)
	argv, env := Apply(p, in, nil, Grant{Jobs: 3}, false)
	want := []string{"go", "test", "-p", "3", "-v", "./...", "--", "-p", "keep"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv=%v want=%v", argv, want)
	}
	if g := getEnv(env, "GOMAXPROCS"); g != "3" {
		t.Fatalf("GOMAXPROCS=%q want 3", g)
	}
}

func TestApplyGradleMavenPytest(t *testing.T) {
	p := Analyze([]string{"./gradlew", "build", "--max-workers=16"})
	argv, _ := Apply(p, []string{"./gradlew", "build", "--max-workers=16"}, nil, Grant{Jobs: 4}, false)
	if !reflect.DeepEqual(argv, []string{"./gradlew", "build", "--max-workers=4"}) {
		t.Fatalf("gradle argv=%v", argv)
	}

	p = Analyze([]string{"mvn", "-T", "1C", "test"})
	argv, _ = Apply(p, []string{"mvn", "-T", "1C", "test"}, nil, Grant{Jobs: 3}, false)
	if !reflect.DeepEqual(argv, []string{"mvn", "test", "-T", "3"}) {
		t.Fatalf("mvn argv=%v", argv)
	}

	p = Analyze([]string{"pytest", "-n", "auto", "tests/"})
	argv, _ = Apply(p, []string{"pytest", "-n", "auto", "tests/"}, nil, Grant{Jobs: 2}, false)
	if !reflect.DeepEqual(argv, []string{"pytest", "tests/", "-n", "2"}) {
		t.Fatalf("pytest argv=%v", argv)
	}
}
