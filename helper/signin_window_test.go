//go:build darwin || linux || windows

package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func assertCleanReactiveGraph(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if s := tt.StaticEffects(); len(s) > 0 {
		t.Errorf("static effects: %v", s)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("owned writes: %v", w)
	}
}

func TestSignInViewExpiredSession(t *testing.T) {
	tr := signInStringsFor("en")
	st := newSignInWindowState(signInSessionInfo{}, tr.expiredText)
	quits := 0
	tt := ui.NewTester(func() {
		renderSignInView(st, tr, func() {}, func() { quits++ })
	}, 420, 360)

	if !tt.HasText(tr.expiredText) {
		t.Fatalf("expected expired text %q in %q", tr.expiredText, tt.Texts())
	}
	if err := tt.Click(tr.cancelBtn); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	if quits != 1 {
		t.Fatalf("quits = %d, want 1", quits)
	}
	assertCleanReactiveGraph(t, tt)
}

func TestSignInViewCredentials2FAAndSignedIn(t *testing.T) {
	tr := signInStringsFor("en")
	st := newSignInWindowState(signInSessionInfo{
		SessionID: "s1",
		CSRF:      "c1",
		SubmitURL: "http://127.0.0.1/submit",
	}, "")
	submits := 0
	quits := 0
	tt := ui.NewTester(func() {
		renderSignInView(st, tr, func() { submits++ }, func() { quits++ })
	}, 420, 360)

	// Enter before password should not submit.
	tt.Type("user@example.com")
	tt.Key(0, ui.KeyEnter)
	if submits != 0 {
		t.Fatalf("expected Enter with empty password not to submit, got %d", submits)
	}

	// Fill password and submit via Enter.
	if err := tt.Click(tr.passwordLabel); err != nil {
		t.Fatalf("focus password: %v", err)
	}
	tt.Type("secret-pass")
	tt.Key(0, ui.KeyEnter)
	if submits != 1 {
		t.Fatalf("submits = %d, want 1", submits)
	}
	if st.appleID.Peek() != "user@example.com" || st.password.Peek() != "secret-pass" {
		t.Fatalf("unexpected credentials: %q / %q", st.appleID.Peek(), st.password.Peek())
	}

	// Busy state updates button label and disables submit.
	st.busy.Set(true)
	tt.Frame()
	if !tt.HasText(tr.signingInBtn) {
		t.Fatalf("expected busy label %q in %q", tr.signingInBtn, tt.Texts())
	}

	// Transition to 2FA step.
	st.busy.Set(false)
	st.needsCode.Set(true)
	st.codePrompt.Set(tr.codeHint)
	tt.Frame()
	if !tt.HasText(tr.codeLabel) || !tt.HasText(tr.verifyBtn) {
		t.Fatalf("expected 2FA step texts, got %q", tt.Texts())
	}

	// Type code and click Verify.
	tt.Type("123456")
	if err := tt.Click(tr.verifyBtn); err != nil {
		t.Fatalf("click verify: %v", err)
	}
	if submits != 2 || st.code.Peek() != "123456" {
		t.Fatalf("submits = %d, code = %q; want 2, 123456", submits, st.code.Peek())
	}

	// Back resets 2FA state and error.
	st.errText.Set("bad code")
	tt.Frame()
	if !tt.HasText("bad code") {
		t.Fatalf("expected error text in %q", tt.Texts())
	}
	if err := tt.Click(tr.backBtn); err != nil {
		t.Fatalf("click back: %v", err)
	}
	if st.needsCode.Peek() || st.code.Peek() != "" || st.errText.Peek() != "" {
		t.Fatalf("back did not clear 2FA state: needsCode=%v code=%q err=%q",
			st.needsCode.Peek(), st.code.Peek(), st.errText.Peek())
	}

	// Signed-in state.
	st.signedIn.Set(true)
	tt.Frame()
	if !tt.HasText(tr.signedInText) {
		t.Fatalf("expected signed-in text %q in %q", tr.signedInText, tt.Texts())
	}

	// Escape shortcut triggers quit.
	tt.Key(0, ui.KeyEscape)
	if quits != 1 {
		t.Fatalf("quits after Escape = %d, want 1", quits)
	}

	// Dark mode switch renders cleanly with adaptive theme.
	tt.SetDark(true)
	tt.Frame()

	assertCleanReactiveGraph(t, tt)
}
