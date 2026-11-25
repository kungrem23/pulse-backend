// Package textpolicy implements the local, deliberately literal text policy.
package textpolicy

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kungrem23/pulse-backend/internal/domain"
)

//go:embed dictionary.json
var dictionary []byte

type Policy struct {
	version string
	phrases [][]string
}

func New(data []byte) (*Policy, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("invalid dictionary encoding")
	}
	var d struct {
		Version   string   `json:"version"`
		Profanity []string `json:"profanity"`
		Explicit  []string `json:"explicit"`
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, errors.New("invalid text dictionary")
	}
	if err := dec.Decode(new(any)); err != io.EOF || strings.TrimSpace(d.Version) == "" || len(d.Profanity) == 0 || len(d.Explicit) == 0 {
		return nil, errors.New("incomplete text dictionary")
	}
	p := &Policy{version: d.Version}
	for _, phrase := range append(d.Profanity, d.Explicit...) {
		t := tokens(phrase)
		if len(t) == 0 {
			return nil, errors.New("empty dictionary entry")
		}
		p.phrases = append(p.phrases, t)
	}
	return p, nil
}
func Default() *Policy {
	p, err := New(dictionary)
	if err != nil {
		panic(err)
	}
	return p
}
func (p *Policy) Version() string { return p.version }
func tokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}
func (p *Policy) Check(s string) error {
	if p == nil || len(p.phrases) == 0 {
		return errors.New("text policy unavailable")
	}
	t := tokens(s)
	for _, phrase := range p.phrases {
		for i := 0; i+len(phrase) <= len(t); i++ {
			match := true
			for j := range phrase {
				if t[i+j] != phrase[j] {
					match = false
					break
				}
			}
			if match {
				return domain.ErrContentRejected
			}
		}
	}
	return nil
}
