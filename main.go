package main

import (
	"context"
	"embed"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var assets embed.FS

type App struct {
	ctx context.Context
}

type TranslationResult struct {
	TranslatedText string `json:"translatedText"`
	DetectedSource string `json:"detectedSource"`
	Engine         string `json:"engine,omitempty"`
	FallbackFrom   string `json:"fallbackFrom,omitempty"`
	FallbackReason string `json:"fallbackReason,omitempty"`
}

func main() {
	app := &App{}
	if err := wails.Run(&options.App{
		Title:              "Translator",
		Width:              760,
		Height:             500,
		DisableResize:      true,
		Frameless:          true,
		StartHidden:        true,
		SingleInstanceLock: &options.SingleInstanceLock{UniqueId: "translate-wails-muradcift"},
		AssetServer:        &assetserver.Options{Assets: assets},
		BackgroundColour:   &options.RGBA{R: 20, G: 20, B: 25, A: 1},
		OnStartup:          app.startup,
		Bind:               []any{app},
	}); err != nil {
		println("Error:", err.Error())
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.startHotkeyLoop()
	a.startKbdHook()
	go func() {
		for range 20 {
			if hwnd := findTranslatorWindow(); hwnd != 0 {
				pref := uint32(dwmwcpRound)
				procDwmSetWindowAttribute.Call(hwnd, dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&pref)), 4)
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()
}

func (a *App) TranslateText(text, source, target string) (TranslationResult, error) {
	return translateText(text, source, target)
}

func (a *App) TranslateTextWithEngine(text, source, target, engine string) (TranslationResult, error) {
	return translateTextWithEngine(text, source, target, engine)
}

func (a *App) CopyText(t string) {
	if t != "" {
		_ = setClipboardText(t)
	}
}
