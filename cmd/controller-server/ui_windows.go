package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"fyne.io/systray"

	"github.com/rafaellucena31/controller/internal/server"
)

// runUI mostra o ícone no system tray e bloqueia até o utilizador escolher Sair.
func runUI(srv *server.Server, logFile string, serveErr <-chan error) {
	addr := srv.Addr().String()
	systray.Run(func() {
		systray.SetIcon(trayIcon())
		systray.SetTitle("controller")
		systray.SetTooltip("controller: " + addr)

		mAddr := systray.AddMenuItem("A escutar em "+addr, "")
		mAddr.Disable()
		mConns := systray.AddMenuItem("Sessões ativas: 0", "")
		mConns.Disable()
		systray.AddSeparator()
		mLog := systray.AddMenuItem("Abrir log", logFile)
		if logFile == "" {
			mLog.Disable()
		}
		mQuit := systray.AddMenuItem("Sair", "Encerrar o servidor")

		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

		go func() {
			tick := time.NewTicker(2 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					mConns.SetTitle(fmt.Sprintf("Sessões ativas: %d", srv.Active()))
				case <-mLog.ClickedCh:
					openWithDefaultApp(logFile)
				case <-mQuit.ClickedCh:
					systray.Quit()
					return
				case <-sig:
					systray.Quit()
					return
				case <-serveErr:
					systray.Quit()
					return
				}
			}
		}()
	}, func() {})
}

func openWithDefaultApp(path string) {
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}
