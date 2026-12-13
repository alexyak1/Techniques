package controllers

import (
	"strings"
	"testing"
)

func TestClubApplicationNormalize(t *testing.T) {
	tests := []struct {
		name    string
		in      clubApplicationInput
		wantErr string // substring of the message, "" for accepted
		want    clubApplicationInput
	}{
		{
			name: "trims and collapses whitespace",
			in:   clubApplicationInput{Name: "  Alingsås   Judo \t Klubb ", City: " Alingsås ", Notes: "  hello  "},
			want: clubApplicationInput{Name: "Alingsås Judo Klubb", City: "Alingsås", Notes: "hello"},
		},
		{
			name: "city and notes are optional",
			in:   clubApplicationInput{Name: "Judo Club"},
			want: clubApplicationInput{Name: "Judo Club"},
		},
		{
			name: "notes keep their line breaks",
			in:   clubApplicationInput{Name: "Judo Club", Notes: "line one\nline two"},
			want: clubApplicationInput{Name: "Judo Club", Notes: "line one\nline two"},
		},
		{name: "name required", in: clubApplicationInput{Name: "   "}, wantErr: "required"},
		{
			// A line break would otherwise reach the email subject.
			name: "line break in name is collapsed, not kept",
			in:   clubApplicationInput{Name: "Club\r\nBcc: x@example.com"},
			want: clubApplicationInput{Name: "Club Bcc: x@example.com"},
		},
		{name: "control character in name", in: clubApplicationInput{Name: "Club\x00"}, wantErr: "control"},
		{name: "control character in city", in: clubApplicationInput{Name: "Club", City: "Town\x07"}, wantErr: "control"},
		{name: "control character in notes", in: clubApplicationInput{Name: "Club", Notes: "a\x1bb"}, wantErr: "aren't allowed"},
		{name: "name too long", in: clubApplicationInput{Name: strings.Repeat("a", maxClubNameLen+1)}, wantErr: "too long"},
		{name: "name at limit", in: clubApplicationInput{Name: strings.Repeat("å", maxClubNameLen)}, want: clubApplicationInput{Name: strings.Repeat("å", maxClubNameLen)}},
		{name: "city too long", in: clubApplicationInput{Name: "Club", City: strings.Repeat("a", maxClubCityLen+1)}, wantErr: "too long"},
		{name: "notes too long", in: clubApplicationInput{Name: "Club", Notes: strings.Repeat("a", maxClubNotesLen+1)}, wantErr: "too long"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in
			msg := in.normalize()
			if tc.wantErr != "" {
				if !strings.Contains(msg, tc.wantErr) {
					t.Fatalf("message = %q, want it to contain %q", msg, tc.wantErr)
				}
				return
			}
			if msg != "" {
				t.Fatalf("unexpected error %q", msg)
			}
			if in != tc.want {
				t.Fatalf("normalized to %+v, want %+v", in, tc.want)
			}
		})
	}
}

// The messages are written into a JSON string by hand, so none may contain a
// character that would break it.
func TestClubApplicationMessagesAreJSONSafe(t *testing.T) {
	bad := []clubApplicationInput{
		{},
		{Name: "a\x00"},
		{Name: "a", City: "b\x00"},
		{Name: "a", Notes: "\x1b"},
		{Name: strings.Repeat("a", maxClubNameLen+1)},
		{Name: "a", City: strings.Repeat("a", maxClubCityLen+1)},
		{Name: "a", Notes: strings.Repeat("a", maxClubNotesLen+1)},
	}
	for _, in := range bad {
		in := in
		msg := in.normalize()
		if msg == "" {
			t.Fatalf("%+v should have been rejected", in)
		}
		if strings.ContainsAny(msg, "\"\\\n") {
			t.Errorf("message %q would break the hand-built JSON", msg)
		}
	}
}

func TestNewTVToken(t *testing.T) {
	a, b := newTVToken(), newTVToken()
	if len(a) != 32 || a == b {
		t.Fatalf("want two distinct 32-char tokens, got %q and %q", a, b)
	}
}
