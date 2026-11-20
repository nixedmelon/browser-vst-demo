package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
	"vst-browser-demo/internal/config"
	"vst-browser-demo/internal/gateway/admission"
	"vst-browser-demo/internal/gateway/instance"
	"vst-browser-demo/internal/gateway/session"
	"vst-browser-demo/internal/gateway/snapshots"
	"vst-browser-demo/internal/gateway/worker"

	"vst-browser-demo/internal/gateway"
	"vst-browser-demo/internal/provision"
	"vst-browser-demo/internal/provision/ec2provider"
)

func main() {
	cfg, err := config.LoadGateway(os.Args[1:], os.Getenv)
	if err != nil {
		log.Fatal(err)
	}

	var instanceProvisioner provision.Provisioner
	var instanceOwner string
	switch cfg.Provisioner.Name {
	case config.ProvisionerNone:
	case config.ProvisionerAWS:
		provisioner, err := ec2provider.New(context.Background(), ec2provider.Options{
			Region:          cfg.Provisioner.AWS.Region,
			ConfigParameter: cfg.Provisioner.AWS.ConfigParameter,
		})
		if err != nil {
			log.Fatalf("AWS provisioner: %v", err)
		}
		instanceProvisioner = provisioner
		instanceOwner = provisioner.Owner()
	}

	var controller *instance.InstanceController

	if instanceProvisioner != nil {
		controller = instance.NewInstanceControllerWithOptions(instanceProvisioner, instance.Options{
			WarmPoolSize: cfg.WarmPoolSize,
			WarmMaxAge:   cfg.WarmMaxAge,
		})
		controller.Start()
		log.Printf("instance provisioner enabled (owner=%s, warm_pool=%d)", instanceOwner, cfg.WarmPoolSize)
	}

	var workerController worker.InstanceController
	if controller != nil {
		workerController = controller
	}

	workerPool := worker.NewPool(workerController, worker.PoolOptions{
		Token:           cfg.WorkerToken,
		SkipIdleReaping: cfg.SkipIdleReaping,
	})

	snapshotService := snapshots.NewService(snapshots.New(snapshots.DefaultLimit))

	limiter := admission.New(admission.Options{
		MaxActiveSessions: cfg.MaxActiveSessions,
		MaxSessionsPerIP:  cfg.MaxSessionsPerIP,
		CreateInterval:    cfg.SessionCreateInterval,
		CreateBurst:       cfg.SessionCreateBurst,
	})

	sessionManager := session.NewSessionManager(workerPool, session.SessionOptions{
		SkipSessionExpiration: cfg.SkipSessionExpiration,
		OnDelete:              limiter.Release,
	}, snapshotService)
	sessionManager.Start()

	server := gateway.CreateServer(sessionManager, snapshotService, workerPool, gateway.ServerOptions{
		AllowedOrigins: cfg.AllowedOrigins,
		Admission:      limiter,
		TrustedProxies: cfg.TrustedProxies,
	})

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	go func() {
		<-stop
		sessionManager.Shutdown()
		if controller != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			controller.Shutdown(ctx)
			cancel()
		}
		os.Exit(0)
	}()

	log.Printf("listening on %s", cfg.Addr)
	log.Fatal(server.Start(cfg.Addr))
}
