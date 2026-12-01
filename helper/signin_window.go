//go:build (darwin && arm64) || (linux && amd64) || (windows && amd64)

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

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
	dlHeading       string
	dlSubtitle      string
	dlConnecting    string
	dlDownloading   string
	dlVerifying     string
	dlExtracting    string
	dlRetryBtn      string
}

func signInStringsFor(lang string) signInStrings {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "zh") {
		return signInStrings{
			windowTitle:     "登录 Apple Music",
			heading:         "登录 Apple Music",
			subtitle:        "使用 Apple ID 登录内置无损引擎。凭据仅发送至 Apple。",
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
			dlHeading:       "准备内置无损引擎",
			dlSubtitle:      "首次使用内置无损引擎需下载运行时组件（约 32 MB），之后可长期复用。",
			dlConnecting:    "正在连接 GitHub Release…",
			dlDownloading:   "正在下载运行时组件…",
			dlVerifying:     "正在校验文件完整性…",
			dlExtracting:    "正在解压并安装…",
			dlRetryBtn:      "重试",
		}
	}
	return signInStrings{
		windowTitle:     "Sign in to Apple Music",
		heading:         "Sign in to Apple Music",
		subtitle:        "Sign in with your Apple ID for built-in lossless playback. Credentials go only to Apple.",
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
		dlHeading:       "Preparing Built-in Lossless Engine",
		dlSubtitle:      "Downloading the native runtime (~32 MB) once for built-in lossless playback.",
		dlConnecting:    "Connecting to GitHub Release…",
		dlDownloading:   "Downloading native runtime…",
		dlVerifying:     "Verifying checksum…",
		dlExtracting:    "Extracting runtime…",
		dlRetryBtn:      "Retry",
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

type signInWindowState struct {
	mu           sync.Mutex
	info         signInSessionInfo
	infoErr      string
	appleID      string
	password     string
	code         string
	needsCode    bool
	busy         bool
	signedIn     bool
	errText      string
	codePrompt   string
	focusedStep  int
	runtimeReady bool
	dlActive     bool
	dlStage      string
	dlBytes      int64
	dlTotal      int64
	dlBps        float64
	dlErr        string
	dlCancel     context.CancelFunc
	win          *mygo.Window
}

func formatBytesMB(n int64) string {
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}

func runSignInWindow(loginURL, lang, appearance, dataDir, pluginDir string) int {
	tr := signInStringsFor(lang)
	needsRuntime := strings.TrimSpace(dataDir) != "" && !nativeRuntimeInstalled(dataDir, pluginDir)
	st := &signInWindowState{
		focusedStep:  0,
		runtimeReady: !needsRuntime,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	info, err := fetchSignInInfo(ctx, loginURL)
	cancel()
	if err != nil {
		st.infoErr = tr.expiredText
	} else {
		st.info = info
	}

	var startRuntimeDownload func()
	startRuntimeDownload = func() {
		st.mu.Lock()
		if st.runtimeReady || st.dlActive {
			st.mu.Unlock()
			return
		}
		dlCtx, dlCancel := context.WithCancel(context.Background())
		st.dlActive = true
		st.dlStage = "downloading"
		st.dlBytes = 0
		st.dlTotal = 0
		st.dlBps = 0
		st.dlErr = ""
		st.dlCancel = dlCancel
		win := st.win
		st.mu.Unlock()
		if win != nil {
			win.Invalidate()
		}

		go func() {
			err := downloadAndInstallNativeRuntime(dlCtx, dataDir, func(p runtimeDownloadProgress) {
				mygo.RunOnMain(func() {
					st.mu.Lock()
					st.dlStage = p.Stage
					st.dlBytes = p.Downloaded
					st.dlTotal = p.Total
					st.dlBps = p.BytesPerSec
					w := st.win
					st.mu.Unlock()
					if w != nil {
						w.Invalidate()
					}
				})
			})
			dlCancel()
			mygo.RunOnMain(func() {
				st.mu.Lock()
				st.dlActive = false
				st.dlCancel = nil
				if err == nil {
					st.runtimeReady = true
					st.dlErr = ""
				} else if !errors.Is(err, context.Canceled) {
					st.dlErr = err.Error()
				}
				w := st.win
				st.mu.Unlock()
				if w != nil {
					w.Invalidate()
				}
			})
		}()
	}

	if needsRuntime && st.infoErr == "" {
		startRuntimeDownload()
	}

	submitClient := &http.Client{Timeout: 120 * time.Second}

	submit := func() {
		st.mu.Lock()
		if st.busy || st.signedIn || st.infoErr != "" {
			st.mu.Unlock()
			return
		}
		appleID := strings.TrimSpace(st.appleID)
		password := st.password
		code := strings.TrimSpace(st.code)
		needsCode := st.needsCode
		info := st.info
		if appleID == "" || password == "" {
			st.errText = tr.missingCredsErr
			st.mu.Unlock()
			return
		}
		if needsCode && code == "" {
			st.errText = tr.missingCodeErr
			st.mu.Unlock()
			return
		}
		st.busy = true
		st.errText = ""
		st.mu.Unlock()

		go func() {
			payload := map[string]string{
				"sessionId": info.SessionID,
				"csrf":      info.CSRF,
				"username":  appleID,
				"password":  password,
			}
			if needsCode {
				payload["code"] = code
			}
			raw, _ := json.Marshal(payload)
			req, rerr := http.NewRequest(http.MethodPost, info.SubmitURL, bytes.NewReader(raw))
			if rerr != nil {
				mygo.RunOnMain(func() {
					st.mu.Lock()
					st.busy = false
					st.errText = tr.networkErr
					st.mu.Unlock()
					if st.win != nil {
						st.win.Invalidate()
					}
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

			mygo.RunOnMain(func() {
				st.mu.Lock()
				st.busy = false
				switch rep.Status {
				case "ok":
					st.signedIn = true
					st.errText = ""
				case "2fa":
					st.needsCode = true
					st.code = ""
					st.errText = ""
					st.codePrompt = tr.codeHint
				default:
					st.errText = rep.Message
					if st.errText == "" {
						st.errText = tr.networkErr
					}
				}
				shouldQuit := st.signedIn
				win := st.win
				st.mu.Unlock()
				if win != nil {
					win.Invalidate()
				}
				if shouldQuit {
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

	mygo.App.SetName(tr.windowTitle)
	mygo.App.WhenReady(func() {
		switch strings.ToLower(strings.TrimSpace(appearance)) {
		case "light":
			mygo.Theme.SetSource(mygo.ThemeLight)
		case "dark":
			mygo.Theme.SetSource(mygo.ThemeDark)
		}

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           tr.windowTitle,
			Width:           420,
			Height:          360,
			MinWidth:        380,
			MinHeight:       320,
			BackgroundColor: "light-dark(#ffffff, #141416)",
			Content: ui.View(func(c *ui.Context) {
				t := c.Theme()
				dark := t.Dark
				bg := ui.Hex("#ffffff")
				cardBg := ui.Hex("#ffffff")
				textCol := ui.Hex("#1d1d1f")
				muted := ui.RGBA(60, 60, 67, 0.65)
				hairline := ui.RGBA(0, 0, 0, 0.1)
				accent := ui.Hex("#d60017")
				if dark {
					bg = ui.Hex("#141416")
					cardBg = ui.Hex("#1c1c1f")
					textCol = ui.Hex("#f5f5f7")
					muted = ui.RGBA(235, 235, 245, 0.58)
					hairline = ui.RGBA(255, 255, 255, 0.09)
					accent = ui.Oklch(0.66, 0.2, 14)
				}
				t.Accent = accent
				t.AccentText = ui.Hex("#ffffff")
				if dark {
					t.AccentHover = accent.MixOklab(ui.Hex("#ffffff"), 0.15)
					t.AccentPressed = accent.MixOklab(ui.Hex("#000000"), 0.15)
				} else {
					t.AccentHover = accent.MixOklab(ui.Hex("#000000"), 0.1)
					t.AccentPressed = accent.MixOklab(ui.Hex("#000000"), 0.2)
				}

				c.OnShortcut(0, ui.KeyEscape, func() {
					mygo.App.Quit()
				})

				st.mu.Lock()
				infoErr := st.infoErr
				needsCode := st.needsCode
				busy := st.busy
				signedIn := st.signedIn
				errText := st.errText
				codePrompt := st.codePrompt
				runtimeReady := st.runtimeReady
				dlActive := st.dlActive
				dlStage := st.dlStage
				dlBytes := st.dlBytes
				dlTotal := st.dlTotal
				dlBps := st.dlBps
				dlErr := st.dlErr
				st.mu.Unlock()

				heading := tr.heading
				subtitle := tr.subtitle
				if !runtimeReady && infoErr == "" {
					heading = tr.dlHeading
					subtitle = tr.dlSubtitle
				}

				ui.Box(c.Key("root")).Fill().Background(bg).Padding(24, 24, 20, 24).Children(func() {
					ui.Column(c.Key("layout")).Fill().Gap(16).Children(func() {
						ui.Column(c.Key("header")).Gap(6).Children(func() {
							ui.Text(c, heading).FontSize(20).FontWeight(700).TextColor(textCol)
							ui.Text(c, subtitle).FontSize(12.5).TextColor(muted).LineHeight(1.4)
						})

						ui.Column(c.Key("card")).AlignSelf(ui.Stretch).Padding(16, 18).Gap(12).
							Radius(12).Background(cardBg).Border(1, hairline).Children(func() {
							switch {
							case infoErr != "":
								ui.Text(c, infoErr).FontSize(13).TextColor(accent).LineHeight(1.45)
								if ui.Button(c.Key("close-expired"), tr.cancelBtn).Clicked() {
									mygo.App.Quit()
								}

							case !runtimeReady:
								stageLabel := tr.dlConnecting
								switch dlStage {
								case "downloading":
									if dlBytes > 0 {
										stageLabel = tr.dlDownloading
									}
								case "verifying":
									stageLabel = tr.dlVerifying
								case "extracting":
									stageLabel = tr.dlExtracting
								}
								ui.Text(c, stageLabel).FontSize(13.5).FontWeight(500).TextColor(textCol)

								var frac float64
								switch {
								case dlStage == "verifying" || dlStage == "extracting":
									frac = 1
								case dlTotal > 0:
									frac = float64(dlBytes) / float64(dlTotal)
									if frac < 0 {
										frac = 0
									} else if frac > 1 {
										frac = 1
									}
								}
								const trackW float32 = 336
								fillW := trackW * float32(frac)
								if dlActive && dlTotal <= 0 && dlStage == "downloading" {
									fillW = trackW * 0.12
								}
								ui.Box(c.Key("dl-track")).Width(trackW).Height(8).Radius(4).Background(hairline).Children(func() {
									if fillW > 0 {
										ui.Box(c.Key("dl-fill")).Width(fillW).Height(8).Radius(4).Background(accent)
									}
								})

								var detail string
								switch {
								case dlTotal > 0:
									pct := int(frac*100 + 0.5)
									detail = fmt.Sprintf("%s / %s · %d%%", formatBytesMB(dlBytes), formatBytesMB(dlTotal), pct)
									if dlStage == "downloading" && dlBps > 0 {
										detail += fmt.Sprintf(" · %.1f MB/s", dlBps/(1024*1024))
									}
								case dlBytes > 0:
									detail = formatBytesMB(dlBytes)
								}
								if detail != "" {
									ui.Text(c, detail).FontSize(12).TextColor(muted)
								}
								if dlErr != "" {
									ui.Text(c, dlErr).FontSize(12).TextColor(accent).LineHeight(1.4)
								}

								ui.Row(c.Key("dl-actions")).Gap(10).AlignItems(ui.Center).Margin(4, 0, 0, 0).Children(func() {
									if dlErr != "" && !dlActive {
										if ui.PrimaryButton(c.Key("dl-retry"), tr.dlRetryBtn).Grow(1).Clicked() {
											startRuntimeDownload()
										}
									}
									if ui.Button(c.Key("dl-cancel"), tr.cancelBtn).Clicked() {
										st.mu.Lock()
										cancelFn := st.dlCancel
										st.mu.Unlock()
										if cancelFn != nil {
											cancelFn()
										}
										mygo.App.Quit()
									}
								})

							case signedIn:
								ui.Text(c, tr.signedInText).FontSize(13.5).FontWeight(500).TextColor(textCol)

							default:
								submitted := false
								if !needsCode {
									ui.Column(c.Key("apple-id-field")).Gap(4).Children(func() {
										ui.Text(c, tr.appleIDLabel).FontSize(12).FontWeight(500).TextColor(muted)
										in := ui.TextInput(c.Key("apple-id"), &st.appleID).
											Label(tr.appleIDLabel).
											FontSize(13).
											AutoFocus()
										if in.Submitted() {
											submitted = true
										}
									})
									ui.Column(c.Key("password-field")).Gap(4).Children(func() {
										ui.Text(c, tr.passwordLabel).FontSize(12).FontWeight(500).TextColor(muted)
										in := ui.TextInput(c.Key("password"), &st.password).
											Label(tr.passwordLabel).
											FontSize(13).
											Password()
										if in.Submitted() {
											submitted = true
										}
									})
								} else {
									if codePrompt == "" {
										codePrompt = tr.codeHint
									}
									ui.Text(c, codePrompt).FontSize(12.5).TextColor(muted).LineHeight(1.4)
									ui.Column(c.Key("code-field")).Gap(4).Children(func() {
										ui.Text(c, tr.codeLabel).FontSize(12).FontWeight(500).TextColor(muted)
										in := ui.TextInput(c.Key("code"), &st.code).
											Label(tr.codeLabel).
											FontSize(14).
											AutoFocus()
										if in.Submitted() {
											submitted = true
										}
									})
								}

								if errText != "" {
									ui.Text(c, errText).FontSize(12).TextColor(accent).LineHeight(1.4)
								}

								btnLabel := tr.signInBtn
								if needsCode {
									btnLabel = tr.verifyBtn
								}
								if busy {
									if needsCode {
										btnLabel = tr.verifyingBtn
									} else {
										btnLabel = tr.signingInBtn
									}
								}
								ready := strings.TrimSpace(st.appleID) != "" && st.password != "" && (!needsCode || strings.TrimSpace(st.code) != "")

								ui.Row(c.Key("actions")).Gap(10).AlignItems(ui.Center).Margin(4, 0, 0, 0).Children(func() {
									if needsCode {
										if ui.Button(c.Key("back"), tr.backBtn).Disabled(busy).Clicked() {
											st.mu.Lock()
											st.needsCode = false
											st.code = ""
											st.errText = ""
											st.mu.Unlock()
										}
									}
									primary := ui.PrimaryButton(c.Key("submit"), btnLabel).Disabled(busy || !ready).Grow(1)
									if primary.Clicked() || (submitted && !busy && ready) {
										submit()
									}
								})
							}
						})
					})
				})
			}),
		})
		st.mu.Lock()
		st.win = win
		st.mu.Unlock()
		win.OnClose(func(*mygo.CloseEvent) {
			st.mu.Lock()
			cancelFn := st.dlCancel
			st.mu.Unlock()
			if cancelFn != nil {
				cancelFn()
			}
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
