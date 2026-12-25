package send

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Token is what Cloud gave this Beacon to send with, written
// "identity.secret". The identity says which sender this is and may be
// shown. The secret is never shown: a Token prints as a fixed word whatever
// it is printed with, and the secret leaves it in one place only, the header
// of a request.
type Token struct {
	// Identity is the part before the first dot.
	Identity string
	secret   string
}

// Format makes every way of printing a Token give the same fixed word.
func (t Token) Format(f fmt.State, verb rune) { io.WriteString(f, "[token]") }

// MarshalText keeps a Token out of anything that is written as JSON or text.
func (t Token) MarshalText() ([]byte, error) { return []byte("[token]"), nil }

// header is the token as a request carries it.
func (t Token) header() string { return "Bearer " + t.Identity + "." + t.secret }

// The token's shape, as Cloud makes it.
var identityRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const secretMost = 512

// Why a token could not be read.
var (
	// ErrTokenFile: the file is not there, or may not be read.
	ErrTokenFile = errors.New("the token's file cannot be read")
	// ErrNotAToken: the file is there and does not hold a token.
	ErrNotAToken = errors.New("the token's file does not hold a token")
)

// ReadToken reads the token from its file. Neither error says anything of
// what the file holds: in a file that is not a token nothing tells which
// part is the secret.
func ReadToken(path string) (Token, error) {
	file, err := os.Open(path)
	if err != nil {
		return Token{}, ErrTokenFile
	}
	defer file.Close()
	// A token is short. More than this is not one.
	data, err := io.ReadAll(io.LimitReader(file, 4<<10))
	if err != nil {
		return Token{}, ErrTokenFile
	}
	return ParseToken(string(data))
}

// ParseToken reads a token as its file holds it: one line, with nothing
// around it but space.
func ParseToken(text string) (Token, error) {
	text = strings.TrimSpace(text)
	identity, secret, found := strings.Cut(text, ".")
	if !found || !identityRe.MatchString(identity) || secret == "" || utf8.RuneCountInString(secret) > secretMost {
		return Token{}, ErrNotAToken
	}
	for _, r := range secret {
		// It goes in one header, so nothing that would end or break one.
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == unicode.ReplacementChar {
			return Token{}, ErrNotAToken
		}
	}
	return Token{Identity: identity, secret: secret}, nil
}

// IsIdentity reports whether text is written as an identity is. What claims
// to be one and is not is never shown.
func IsIdentity(text string) bool { return identityRe.MatchString(text) }
