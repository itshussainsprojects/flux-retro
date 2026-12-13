package imageref

import "testing"

// Spec: FLX-1 (image name is the reference as written, minus tag and digest).
func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		want Ref
	}{
		{"nginx", Ref{Name: "nginx"}},
		{"nginx:1.27", Ref{Name: "nginx", Tag: "1.27"}},
		{"ghcr.io/stefanprodan/podinfo:6.5.0", Ref{Name: "ghcr.io/stefanprodan/podinfo", Tag: "6.5.0"}},
		{"localhost:5000/app", Ref{Name: "localhost:5000/app"}},
		{"localhost:5000/app:v1", Ref{Name: "localhost:5000/app", Tag: "v1"}},
		{"app@sha256:abc", Ref{Name: "app", Digest: "sha256:abc"}},
		{"reg.io/app:v1@sha256:abc", Ref{Name: "reg.io/app", Tag: "v1", Digest: "sha256:abc"}},
	}
	for _, c := range cases {
		got := Parse(c.in)
		if got != c.want {
			t.Errorf("Parse(%q) = %+v, want %+v", c.in, got, c.want)
		}
		if got.String() != c.in {
			t.Errorf("Parse(%q).String() = %q, want round trip", c.in, got.String())
		}
	}
}

// Spec: GIT-11 (tag syntax).
func TestValidTag(t *testing.T) {
	for _, ok := range []string{"1.0.0", "v1", "main-abc123-1700000000", "_x", "latest"} {
		if !ValidTag(ok) {
			t.Errorf("ValidTag(%q) = false", ok)
		}
	}
	long := make([]byte, 129)
	for i := range long {
		long[i] = 'a'
	}
	for _, bad := range []string{"", "-x", ".x", "a b", "a:b", "a/b", "a\nb", "x # y", string(long)} {
		if ValidTag(bad) {
			t.Errorf("ValidTag(%q) = true", bad)
		}
	}
}
