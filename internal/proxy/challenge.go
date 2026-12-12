package proxy

// ChallengeDir is where the answer to a certificate authority's question
// goes, for a proxy that brrito gets the certificate for: the proxy hands it
// out on port 80. It is outside /etc, since it holds nothing but what an
// apply puts there and takes away again.
const ChallengeDir = "/var/lib/brrito/acme-challenge"

// challengePath is where a certificate authority asks for the proof that a
// machine answers for a name, as RFC 8555 has it.
const challengePath = "/.well-known/acme-challenge/"

// ChallengeFile is where the answer for a token goes.
func ChallengeFile(token string) string {
	return ChallengeDir + "/" + token
}
