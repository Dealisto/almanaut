// Command almanaut-control polls for locally authorized systemd timer actions.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/controlhost"
)

func main() {
	config := flag.String("config", controlhost.DefaultConfig, "absolute path to the private configuration file")
	once := flag.Bool("once", false, "poll each configured job once")
	var restore string
	flag.Func("restore", "restore the original state of the named local target offline", func(target string) error {
		if !ctrl.ValidTarget(target) {
			return errors.New("invalid local target ID")
		}
		restore = target
		return nil
	})
	flag.Parse()
	if flag.NArg() != 0 || *once && restore != "" {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	backend := &controlhost.Systemd{StateDir: controlhost.DefaultState}
	if err := controlhost.Run(ctx, *config, *once, restore, backend); err != nil {
		log.Fatal(err)
	}
}
