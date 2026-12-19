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

// LocalChallengeURL is where the proxy on this machine hands out the answer
// for a token, asked over loopback. Port 80 is the one the authority asks
// on. The request names no host, and the server that takes it is the one
// for 127.0.0.1: brrito's, the default on port 80, unless the machine has a
// server that listens on 127.0.0.1 or is named so.
func LocalChallengeURL(token string) string {
	return "http://127.0.0.1" + challengePath + token
}
