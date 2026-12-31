package model

import (
	"errors"
	"strings"
	"testing"
)

func TestOutputReservationGap(t *testing.T) {
	for _, tc := range []struct {
		text                        string
		input, output, window, over int
	}{
		{"Input tokens (670,071) plus max_tokens (384,000) total 1,054,071, which exceeds the model context limit 1,048,576", 670071, 384000, 1048576, 5495},
		{"input length and max_tokens exceed context limit: 188059 + 20000 > 200000", 188059, 20000, 200000, 8059},
		{"prompt is too long: 137500 tokens > 135000", 137500, 0, 135000, 2500},
	} {
		err := errors.New(tc.text)
		got := ParseContextOverflow(err)
		if got == nil || got.ActualTokens != tc.input || got.ReservedTokens != tc.output || got.LimitTokens != tc.window || got.TokenGap != tc.over || ClassifyError(err) != ErrCategoryContextOverflow {
			t.Errorf("%s: %+v", tc.text, got)
		}
		if tc.output > 0 && !strings.Contains(FriendlyAPIError(err, "", ""), "Lower the output limit") {
			t.Error("no output action")
		}
	}
	if ParseContextOverflow(errors.New("120 + 80 > 200")) != nil {
		t.Fatal("false overflow")
	}
	if got := FriendlyAPIError(errors.New("413 Payload too large"), "", ""); !strings.Contains(got, "attachment") || strings.Contains(got, "/compact") {
		t.Fatal(got)
	}
}

func TestLocalContextErrorDoesNotBlameProvider(t *testing.T) {
	err := &LocalContextError{Detail: "Estimated input exceeds the available window"}
	if got := FriendlyAPIError(err, "provider", "model"); got != err.Detail {
		t.Error(got)
	}
}
