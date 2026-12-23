package domain

import "testing"

func TestLeastTrust(t *testing.T) {
	for _, c := range [][3]string{{"", TrustEdge, TrustEdge}, {TrustCode, TrustEdge, TrustEdge}, {TrustEdge, TrustCode, TrustEdge},
		{TrustEdge, TrustAgent, TrustAgent}, {TrustAgent, TrustEdge, TrustAgent}, {TrustOperator, TrustCode, TrustOperator}} {
		if got := LeastTrust(c[0], c[1]); got != c[2] {
			t.Errorf("LeastTrust(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}
