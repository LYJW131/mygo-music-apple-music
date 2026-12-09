//go:build darwin || linux || windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func signInWindowSupported() bool { return true }

type signInSessionInfo struct {
	SessionID string `json:"sessionId"`
	CSRF      string `json:"csrf"`
	SubmitURL string `json:"submitUrl"`
}

type signInSubmitReply struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

type signInStrings struct {
	windowTitle     string
	heading         string
	subtitle        string
	appleIDLabel    string
	passwordLabel   string
	codeLabel       string
	codeHint        string
	signInBtn       string
	signingInBtn    string
	verifyBtn       string
	verifyingBtn    string
	backBtn         string
	cancelBtn       string
	signedInText    string
	expiredText     string
	missingCredsErr string
	missingCodeErr  string
	networkErr      string
}

func signInStringsFor(lang string) signInStrings {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "zh") {
		return signInStrings{
			windowTitle:     "登录 Apple Music",
			heading:         "登录 Apple Music",
			subtitle:        "使用 Apple ID 直接登录，开箱播放无损与杜比全景声。凭据仅发送至 Apple。",
			appleIDLabel:    "Apple ID",
			passwordLabel:   "密码",
			codeLabel:       "双重认证验证码",
			codeHint:        "请输入受信任设备收到的 6 位验证码。",
			signInBtn:       "登录",
			signingInBtn:    "正在登录…",
			verifyBtn:       "验证并登录",
			verifyingBtn:    "正在验证…",
			backBtn:         "返回",
			cancelBtn:       "取消",
			signedInText:    "登录成功，正在关闭窗口…",
			expiredText:     "登录会话已过期，请返回应用重新发起登录。",
			missingCredsErr: "请输入 Apple ID 和密码。",
			missingCodeErr:  "请输入 6 位验证码。",
			networkErr:      "无法连接到本地登录服务，请重试。",
		}
	}
	return signInStrings{
		windowTitle:     "Sign in to Apple Music",
		heading:         "Sign in to Apple Music",
		subtitle:        "Sign in with your Apple ID for native lossless and Dolby Atmos playback. Credentials go only to Apple.",
		appleIDLabel:    "Apple ID",
		passwordLabel:   "Password",
		codeLabel:       "Verification Code",
		codeHint:        "Enter the 6-digit verification code sent to your trusted device.",
		signInBtn:       "Sign In",
		signingInBtn:    "Signing in…",
		verifyBtn:       "Verify",
		verifyingBtn:    "Verifying…",
		backBtn:         "Back",
		cancelBtn:       "Cancel",
		signedInText:    "Signed in. Closing window…",
		expiredText:     "This sign-in session expired. Return to the app and try again.",
		missingCredsErr: "Enter your Apple ID and password.",
		missingCodeErr:  "Enter the 6-digit verification code.",
		networkErr:      "Could not reach the local sign-in service. Try again.",
	}
}

func signInInfoURL(loginURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(loginURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid login URL")
	}
	if strings.HasSuffix(u.Path, "/login") {
		u.Path = u.Path + "/info"
	} else {
		u.Path = strings.TrimRight(u.Path, "/") + "/info"
	}
	return u.String(), nil
}

func fetchSignInInfo(ctx context.Context, loginURL string) (signInSessionInfo, error) {
	infoURL, err := signInInfoURL(loginURL)
	if err != nil {
		return signInSessionInfo{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, infoURL, nil)
	if err != nil {
		return signInSessionInfo{}, err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return signInSessionInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return signInSessionInfo{}, fmt.Errorf("session unavailable (HTTP %d)", resp.StatusCode)
	}
	var info signInSessionInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&info); err != nil {
		return signInSessionInfo{}, err
	}
	if info.SessionID == "" || info.CSRF == "" || info.SubmitURL == "" {
		return signInSessionInfo{}, fmt.Errorf("incomplete login session metadata")
	}
	return info, nil
}

type signInCardMode int

const (
	cardModeForm signInCardMode = iota
	cardModeExpired
	cardModeSignedIn
)

type signInWindowState struct {
	info       signInSessionInfo
	infoErr    string
	appleID    *ui.Signal[string]
	password   *ui.Signal[string]
	code       *ui.Signal[string]
	needsCode  *ui.Signal[bool]
	busy       *ui.Signal[bool]
	signedIn   *ui.Signal[bool]
	errText    *ui.Signal[string]
	codePrompt *ui.Signal[string]
}

func newSignInWindowState(info signInSessionInfo, infoErr string) *signInWindowState {
	return &signInWindowState{
		info:       info,
		infoErr:    infoErr,
		appleID:    ui.NewSignal(""),
		password:   ui.NewSignal(""),
		code:       ui.NewSignal(""),
		needsCode:  ui.NewSignal(false),
		busy:       ui.NewSignal(false),
		signedIn:   ui.NewSignal(false),
		errText:    ui.NewSignal(""),
		codePrompt: ui.NewSignal(""),
	}
}

var (
	signInLightAccent = s.Hex("#d60017")
	signInDarkAccent  = s.Oklch(0.66, 0.2, 14)

	signInBg       = s.LightDark(s.Hex("#ffffff"), s.Hex("#141416"))
	signInCardBg   = s.LightDark(s.Hex("#ffffff"), s.Hex("#1c1c1f"))
	signInText     = s.LightDark(s.Hex("#1d1d1f"), s.Hex("#f5f5f7"))
	signInMuted    = s.LightDark(s.RGBA(60, 60, 67, 0.65), s.RGBA(235, 235, 245, 0.58))
	signInHairline = s.LightDark(s.RGBA(0, 0, 0, 0.1), s.RGBA(255, 255, 255, 0.09))
	signInAccent   = s.LightDark(signInLightAccent, signInDarkAccent)
)

func signInThemes() (*ui.Theme, *ui.Theme) {
	white := s.Hex("#ffffff")
	black := s.Hex("#000000")

	light := ui.LightTheme().WithAccent(signInLightAccent)
	light.Accent = signInLightAccent
	light.AccentText = white
	light.AccentHover = signInLightAccent.MixOklab(black, 0.1)
	light.AccentPressed = signInLightAccent.MixOklab(black, 0.2)

	dark := ui.DarkTheme().WithAccent(signInDarkAccent)
	dark.Accent = signInDarkAccent
	dark.AccentText = white
	dark.AccentHover = signInDarkAccent.MixOklab(white, 0.15)
	dark.AccentPressed = signInDarkAccent.MixOklab(black, 0.15)

	return light, dark
}

func renderSignInView(
	st *signInWindowState,
	tr signInStrings,
	submit func(),
	quit func(),
) {
	c := ui.Current()
	light, dark := signInThemes()
	c.SetThemes(light, dark)

	ui.Shortcut(0, ui.KeyEscape, quit)

	cardMode := func() signInCardMode {
		switch {
		case st.infoErr != "":
			return cardModeExpired
		case st.signedIn.Get():
			return cardModeSignedIn
		default:
			return cardModeForm
		}
	}

	ui.Box().Key("root").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(signInBg),
		s.Padding(24, 24, 20, 24),
	).Children(func() {
		ui.Column().Key("layout").Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(16)).Children(func() {
			ui.Column().Key("header").Style(s.Gap(6)).Children(func() {
				ui.Text(tr.heading).Style(s.FontSize(20), s.FontWeight(700), s.TextColor(signInText))
				ui.Text(tr.subtitle).Style(s.FontSize(12.5), s.TextColor(signInMuted), s.LineHeight(1.4))
			})

			ui.Column().Key("card").Style(
				s.AlignSelf(s.Stretch),
				s.Padding(16, 18),
				s.Gap(12),
				s.Radius(12),
				s.Background(signInCardBg),
				s.BorderWidth(1),
				s.BorderColor(signInHairline),
			).Children(func() {
				ui.DynamicOn(cardMode, func(mode signInCardMode) {
					switch mode {
					case cardModeExpired:
						ui.Text(st.infoErr).Style(s.FontSize(13), s.TextColor(signInAccent), s.LineHeight(1.45))
						ui.Button(tr.cancelBtn).Key("close-expired").OnClick(quit)

					case cardModeSignedIn:
						ui.Text(tr.signedInText).Style(s.FontSize(13.5), s.FontWeight(500), s.TextColor(signInText))

					default:
						ready := ui.NewMemo(func() bool {
							if strings.TrimSpace(st.appleID.Get()) == "" || st.password.Get() == "" {
								return false
							}
							if st.needsCode.Get() && strings.TrimSpace(st.code.Get()) == "" {
								return false
							}
							return true
						})

						submitIfReady := func() {
							if !st.busy.Peek() && ready.Peek() {
								submit()
							}
						}

						ui.Show(func() bool { return !st.needsCode.Get() }, func() {
							ui.Column().Key("apple-id-field").Style(s.Gap(4)).Children(func() {
								ui.Text(tr.appleIDLabel).Style(s.FontSize(12), s.FontWeight(500), s.TextColor(signInMuted))
								ui.TextInput(st.appleID).
									OnSubmit(submitIfReady).
									Key("apple-id").
									Label(tr.appleIDLabel).
									Style(s.FontSize(13)).
									AutoFocus()
							})
							ui.Column().Key("password-field").Style(s.Gap(4)).Children(func() {
								ui.Text(tr.passwordLabel).Style(s.FontSize(12), s.FontWeight(500), s.TextColor(signInMuted))
								ui.TextInput(st.password).
									Password(true).
									OnSubmit(submitIfReady).
									Key("password").
									Label(tr.passwordLabel).
									Style(s.FontSize(13))
							})
						}, func() {
							ui.Text(func() string {
								if p := st.codePrompt.Get(); p != "" {
									return p
								}
								return tr.codeHint
							}).Style(s.FontSize(12.5), s.TextColor(signInMuted), s.LineHeight(1.4))
							ui.Column().Key("code-field").Style(s.Gap(4)).Children(func() {
								ui.Text(tr.codeLabel).Style(s.FontSize(12), s.FontWeight(500), s.TextColor(signInMuted))
								ui.TextInput(st.code).
									OnSubmit(submitIfReady).
									Key("code").
									Label(tr.codeLabel).
									Style(s.FontSize(14)).
									AutoFocus()
							})
						})

						ui.Show(func() bool { return st.errText.Get() != "" }, func() {
							ui.Text(st.errText).Style(s.FontSize(12), s.TextColor(signInAccent), s.LineHeight(1.4))
						})

						btnLabel := func() string {
							needsCode := st.needsCode.Get()
							if st.busy.Get() {
								if needsCode {
									return tr.verifyingBtn
								}
								return tr.signingInBtn
							}
							if needsCode {
								return tr.verifyBtn
							}
							return tr.signInBtn
						}

						ui.Row().Key("actions").Style(s.Gap(10), s.Align(s.Center), s.Margin(4, 0, 0, 0)).Children(func() {
							ui.Show(st.needsCode, func() {
								ui.Button(tr.backBtn).Key("back").Disabled(st.busy).OnClick(func() {
									st.needsCode.Set(false)
									st.code.Set("")
									st.errText.Set("")
								})
							})
							ui.PrimaryButton(btnLabel).
								Key("submit").
								Disabled(func() bool { return st.busy.Get() || !ready.Get() }).
								Style(s.Grow(1)).
								OnClick(submit)
						})
					}
				})
			})
		})
	})
}

func runSignInWindow(loginURL, lang, appearance string) int {
	tr := signInStringsFor(lang)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	info, err := fetchSignInInfo(ctx, loginURL)
	cancel()
	infoErr := ""
	if err != nil {
		infoErr = tr.expiredText
	}

	st := newSignInWindowState(info, infoErr)
	submitClient := &http.Client{Timeout: 120 * time.Second}

	mygo.App.SetName(tr.windowTitle)
	mygo.App.WhenReady(func() {
		switch strings.ToLower(strings.TrimSpace(appearance)) {
		case "light":
			mygo.Theme.SetSource(mygo.ThemeLight)
		case "dark":
			mygo.Theme.SetSource(mygo.ThemeDark)
		}

		var win *mygo.Window

		submit := func() {
			if st.busy.Peek() || st.signedIn.Peek() || st.infoErr != "" {
				return
			}
			appleID := strings.TrimSpace(st.appleID.Peek())
			password := st.password.Peek()
			code := strings.TrimSpace(st.code.Peek())
			needsCode := st.needsCode.Peek()
			if appleID == "" || password == "" {
				st.errText.Set(tr.missingCredsErr)
				return
			}
			if needsCode && code == "" {
				st.errText.Set(tr.missingCodeErr)
				return
			}
			st.busy.Set(true)
			st.errText.Set("")

			go func() {
				payload := map[string]string{
					"sessionId": st.info.SessionID,
					"csrf":      st.info.CSRF,
					"username":  appleID,
					"password":  password,
				}
				if needsCode {
					payload["code"] = code
				}
				raw, _ := json.Marshal(payload)
				req, rerr := http.NewRequest(http.MethodPost, st.info.SubmitURL, bytes.NewReader(raw))
				if rerr != nil {
					win.Update(func() {
						st.busy.Set(false)
						st.errText.Set(tr.networkErr)
					})
					return
				}
				req.Header.Set("Content-Type", "application/json")
				resp, derr := submitClient.Do(req)
				var rep signInSubmitReply
				if derr != nil {
					rep = signInSubmitReply{Status: "error", Message: tr.networkErr}
				} else {
					body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
					_ = resp.Body.Close()
					if json.Unmarshal(body, &rep) != nil || rep.Status == "" {
						rep = signInSubmitReply{Status: "error", Message: fmt.Sprintf("HTTP %d", resp.StatusCode)}
					}
				}

				win.Update(func() {
					st.busy.Set(false)
					switch rep.Status {
					case "ok":
						st.signedIn.Set(true)
						st.errText.Set("")
					case "2fa":
						st.needsCode.Set(true)
						st.code.Set("")
						st.errText.Set("")
						st.codePrompt.Set(tr.codeHint)
					default:
						msg := rep.Message
						if msg == "" {
							msg = tr.networkErr
						}
						st.errText.Set(msg)
					}
					if st.signedIn.Peek() {
						go func() {
							time.Sleep(350 * time.Millisecond)
							mygo.RunOnMain(func() {
								mygo.App.Quit()
							})
						}()
					}
				})
			}()
		}

		quit := func() {
			mygo.App.Quit()
		}

		win = mygo.NewWindow(mygo.WindowOptions{
			Title:           tr.windowTitle,
			Width:           420,
			Height:          360,
			MinWidth:        380,
			MinHeight:       320,
			BackgroundColor: "light-dark(#ffffff, #141416)",
			Content: ui.View(func() {
				renderSignInView(st, tr, submit, quit)
			}),
		})
		win.OnClose(func(*mygo.CloseEvent) {
			mygo.App.Quit()
		})
		win.Show()
		win.Focus()
		if shotPath := strings.TrimSpace(os.Getenv("AMHELPER_SIGNIN_SHOT")); shotPath != "" {
			go func() {
				time.Sleep(600 * time.Millisecond)
				if png, err := win.CapturePage(); err == nil {
					_ = os.WriteFile(shotPath, png, 0o644)
				}
				mygo.RunOnMain(func() { mygo.App.Quit() })
			}()
		}
	})

	if err := mygo.App.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "amhelper signin window: %v\n", err)
		return 1
	}
	return 0
}
