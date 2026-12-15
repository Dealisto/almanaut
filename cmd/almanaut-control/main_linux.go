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
	recoverClock := flag.Bool("recover-clock", false, "establish a new request epoch after correcting the host clock offline")
	var restore string
	flag.Func("restore", "restore the original state of the named local target offline", func(target string) error {
		if !ctrl.ValidTarget(target) {
			return errors.New("invalid local target ID")
		}
		restore = target
		return nil
	})
	flag.Parse()
	if flag.NArg() != 0 || *once && (restore != "" || *recoverClock) || *recoverClock && restore != "" {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	backend := &controlhost.Systemd{StateDir: controlhost.DefaultState}
	if err := controlhost.Run(ctx, *config, *once, *recoverClock, restore, backend); err != nil {
		log.Fatal(err)
	}
}
