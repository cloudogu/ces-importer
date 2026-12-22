package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/cloudogu/ces-importer/api/importer"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/cloudogu/ces-importer/logging"
	"github.com/cloudogu/ces-importer/mail"
	"github.com/cloudogu/ces-importer/migration"
	"github.com/cloudogu/ces-importer/systeminfo"
	"github.com/cloudogu/k8s-registry-lib/dogu"
	"github.com/cloudogu/k8s-registry-lib/repository"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())

	clusterConfig, err := ctrl.GetConfig()
	if err != nil {
		panic(fmt.Errorf("failed to read kube config: %w", err))
	}

	cfg, err := configuration.ReadCoordinatorConfig()
	if err != nil {
		panic(fmt.Errorf("failed to read config: %w", err))
	}

	initLog := func() error {
		return logging.InitStructuredLogger(
			logging.WithLevel(cfg.Logging.Level),
			logging.WithComponent("ces-importer"),
			logging.WithFile(logging.PathAppLogFile),
		)
	}

	if lErr := initLog(); lErr != nil {
		panic(fmt.Errorf("failed to initialize logger: %w", lErr))
	}

	exportAPIService := exporter.NewServiceFromConfig(
		cfg.API, cfg.ExcludedDogus...,
	)

	k8sClientSet, err := importer.CreateK8SClientSet(clusterConfig, cfg.Namespace)
	if err != nil {
		panic(fmt.Errorf("failed to create clients for kubernetes: %v", err))
	}

	systemInfoProvider, err := systeminfo.NewSystemInfoProvider(k8sClientSet.Component, k8sClientSet.Dogu, exportAPIService.SystemInfoService)
	if err != nil {
		panic(fmt.Errorf("failed to create systemInfo provider: %w", err))
	}

	if cfg.Migration.ExecutePreflightCheck {
		preflightExecuter := newPreflightExecuter(exportAPIService.HealthService, exportAPIService.ExportDoguService, systemInfoProvider, k8sClientSet.Secret)
		preflightExecuter.testSSHConnection = preflightSSH(exportAPIService)
		err = preflightExecuter.runPreflightCheck(ctx, cfg)
		if err != nil {
			panic(fmt.Errorf("preflight check failed: %w", err))
		}
		slog.Info("preflight check was successful")
	}

	targetResources, err := newDiscoveryClient(clusterConfig)
	if err != nil {
		panic(fmt.Errorf("failed to create target discovery client: %w", err))
	}
	migrator, err := createMigrator(k8sClientSet, targetResources, cfg, initLog, exportAPIService, systemInfoProvider)
	if err != nil {
		panic(fmt.Errorf("failed to create migrator: %w", err))
	}

	// start migration-loops
	migrationDone := make(chan struct{})
	defer close(migrationDone)

	go func() {
		if mErr := migration.Run(ctx, cfg.FinalTimestamp, cfg.RegularCron, cfg.ChangeFQDN, migrator, k8sClientSet.ConfigMap); mErr != nil {
			slog.Error("failed to run migration", "cause", mErr.Error())
		}

		migrationDone <- struct{}{}
	}()

	// Wait for interrupt signals to gracefully shut down the server with a timeout of 5 seconds.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	<-quit
	slog.Info("Shutdown ces-importer ...")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	// Cancel main context
	cancel()

	select {
	case <-shutdownCtx.Done():
		slog.Info("graceful shutdown-timeout of 5 seconds reached, forcing exit")
	case <-migrationDone:
		slog.Info("Migration has been stopped.")
	}

	slog.Info("exiting")
}

func newSystemInfoValidator(targetResources client.Reader, cfg configuration.General, source *exporter.SystemInfoService) *systeminfo.Validator {
	return systeminfo.NewMultinodeValidator(cfg.ExcludedDogus, source.GetResources, newTargetInventoryReader(targetResources, cfg.Namespace))
}

func newTargetInventoryReader(targetResources client.Reader, namespace string) func(context.Context) ([]discovery.Resource, error) {
	reader := discovery.New(targetResources)
	return func(ctx context.Context) ([]discovery.Resource, error) {
		return reader.Resources(ctx, namespace, nil)
	}
}

func createMigrator(k8sClientSet importer.K8sClients, targetResources client.Client, cfg configuration.Coordinator, initLog migration.LogInitializerFunc, exportAPIService *exporter.Service, systemInfoProvider *systeminfo.Provider) (*migration.Migrator, error) {
	exportAPIService.MaintenanceModeService.SetMessage(cfg.Migration.MaintenanceModeMessage.Title, cfg.Migration.MaintenanceModeMessage.Text)

	jobService, err := migration.NewJobService(migration.JobServiceDependencies{
		JobProviderDependencies: migration.JobProviderDependencies{
			JobContainerConfig: cfg.JobContainer,
			SSHConfig:          cfg.SSH,
			APIConfig:          cfg.API,
			APIKey:             cfg.API.ExporterApiKey,
			DoguVolumeBasePath: cfg.JobConfig.DoguVolumeBasePath,
			TargetResources:    targetResources,
			TargetNamespace:    cfg.Namespace,
			ExcludedDogus:      cfg.ExcludedDogus,
		},
		JobClient:    k8sClientSet.Job,
		PodClient:    k8sClientSet.Pod,
		GetLogWriter: logging.GetWriter,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create a new job service: %v", err)
	}

	// Validate Secrets
	if vErr := cfg.ValidateSecrets(context.Background(), k8sClientSet.Secret); vErr != nil {
		return nil, fmt.Errorf("found invalid secrets in configuration: %w", vErr)
	}

	exportModeValidator := migration.NewExportModeValidatorApiClient(exportAPIService.ExportModeService)

	systemInfoValidator := newSystemInfoValidator(targetResources, cfg.General, exportAPIService.SystemInfoService)

	doguDescriptorRepo := dogu.NewLocalDoguDescriptorRepository(k8sClientSet.ConfigMap)

	doguVolumeResizer := systeminfo.NewDoguVolumeResizer(k8sClientSet.Dogu, k8sClientSet.Pvc, doguDescriptorRepo, cfg.ExcludedDogus)

	mailSender, err := mail.CreateSender(
		cfg.Smtp,
		cfg.ExporterHost,
		[]string{logging.PathAppLogFile},
		repository.NewGlobalConfigRepository(k8sClientSet.ConfigMap),
	)
	if err != nil {
		return nil, fmt.Errorf("error creating mailSender: %w", err)
	}

	return migration.NewMigrator(migration.MigratorDependencies{
		PreparePlan: func(ctx context.Context, info, target *migration.SystemInfo) (*migration.Plan, error) {
			if !info.IsMultinode || info.LegacyExporter {
				if info.LegacyExporter {
					selected, err := discovery.New(targetResources).Inventory(ctx, cfg.Namespace, discovery.WithCategories(discovery.DoguV3, discovery.Component), discovery.WithoutDogus(cfg.ExcludedDogus...))
					if err != nil {
						return nil, err
					}
					if len(selected.Owners) > 0 {
						return nil, fmt.Errorf("legacy exporter cannot migrate V3 dogus or stateful components")
					}
				}
				return nil, exportModeValidator.Validate(ctx)
			}
			if err := exportAPIService.ValidateActive(ctx); err != nil {
				return nil, err
			}
			inventory, err := discovery.New(targetResources).Inventory(ctx, cfg.Namespace, discovery.WithoutDogus(cfg.ExcludedDogus...))
			if err != nil {
				return nil, err
			}
			plan, err := migration.BuildPlan(ctx, inventory, target.Resources, info.Resources, exportAPIService.Exports)
			if err != nil {
				return nil, err
			}
			plan.Target = importer.NewTargetControl(targetResources, cfg.Namespace, k8sClientSet.DoguControl, plan.Owners, inventory, target.Resources)
			return plan, nil
		},
		SystemInfoProvider:     systemInfoProvider,
		SystemInfoValidator:    systemInfoValidator,
		DoguVolumeResizer:      doguVolumeResizer,
		MaintenanceModeHandler: exportAPIService.MaintenanceModeService,
		JobRunner:              jobService,
		DoguStopper:            k8sClientSet.DoguControl,
		DoguStarter:            k8sClientSet.DoguControl,
		ComponentController:    importer.NewComponentControl(targetResources, cfg.Namespace),
		BlueprintStopper:       k8sClientSet.BlueprintControl,
		BlueprintStarter:       k8sClientSet.BlueprintControl,
		MailSender:             mailSender,
		LogInitializerFunc:     initLog,
	}), nil
}
