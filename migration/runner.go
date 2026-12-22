package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
)

type ExportModeValidator interface {
	Validate(ctx context.Context) error
}

type SystemInfoProvider interface {
	GetExporterSystemInfo(ctx context.Context) (*SystemInfo, error)
	GetImporterSystemInfo(ctx context.Context) (*SystemInfo, error)
}

type SystemInfoValidator interface {
	Validate(ctx context.Context, exporterInfo *SystemInfo, importerInfo *SystemInfo) error
}

// PVCPlanner checks the complete inventory without writing and returns the V2 work for this run.
type PVCPlanner func(context.Context, []discovery.Resource) (func(context.Context) error, error)

type DoguVolumeResizer interface {
	ResizeDogusIfNeeded(ctx context.Context, exporterDogus []Dogu, importerDogus []Dogu) error
}

type DoguStopper interface {
	StopAll(ctx context.Context) error
}

type DoguStarter interface {
	StartAll(ctx context.Context) error
}
type ComponentController interface {
	StopAll(ctx context.Context) error
	StartAll(ctx context.Context) error
}

type BlueprintStopper interface {
	StopBlueprint(ctx context.Context) error
}

type BlueprintStarter interface {
	StartBlueprint(ctx context.Context) error
}

// JobRunner runs the import job. The options restrict which target claims it mounts.
type JobRunner interface {
	Run(ctx context.Context, opts ...discovery.QueryOption) error
}

type MaintenanceModeHandler interface {
	Enable(ctx context.Context) error
	Disable(ctx context.Context) error
}

type MailSender interface {
	Send(ctx context.Context, isFinal bool, migrationResult error, startTime time.Time, endTime time.Time) error
}

type LogInitializerFunc func() error

type Migrator struct {
	planPVCs               PVCPlanner
	excludedDogus          []string
	exportModeValidator    ExportModeValidator
	systemInfoProvider     SystemInfoProvider
	systemInfoValidator    SystemInfoValidator
	doguVolumeResizer      DoguVolumeResizer
	maintenanceModeHandler MaintenanceModeHandler
	mailSender             MailSender
	jobRunner              JobRunner
	doguStopper            DoguStopper
	doguStarter            DoguStarter
	componentController    ComponentController
	blueprintStopper       BlueprintStopper
	blueprintStarter       BlueprintStarter
	initializeLogger       LogInitializerFunc
}

type MigratorDependencies struct {
	PlanPVCs      PVCPlanner
	ExcludedDogus []string
	ExportModeValidator
	SystemInfoProvider
	SystemInfoValidator
	DoguVolumeResizer
	MaintenanceModeHandler
	MailSender
	LogInitializerFunc
	JobRunner
	DoguStopper
	DoguStarter
	ComponentController
	BlueprintStopper
	BlueprintStarter
}

func NewMigrator(dependencies MigratorDependencies) *Migrator {
	return &Migrator{
		planPVCs:               dependencies.PlanPVCs,
		excludedDogus:          dependencies.ExcludedDogus,
		exportModeValidator:    dependencies.ExportModeValidator,
		systemInfoProvider:     dependencies.SystemInfoProvider,
		systemInfoValidator:    dependencies.SystemInfoValidator,
		doguVolumeResizer:      dependencies.DoguVolumeResizer,
		maintenanceModeHandler: dependencies.MaintenanceModeHandler,
		mailSender:             dependencies.MailSender,
		jobRunner:              dependencies.JobRunner,
		doguStopper:            dependencies.DoguStopper,
		doguStarter:            dependencies.DoguStarter,
		componentController:    dependencies.ComponentController,
		blueprintStopper:       dependencies.BlueprintStopper,
		blueprintStarter:       dependencies.BlueprintStarter,
		initializeLogger:       dependencies.LogInitializerFunc,
	}
}

func (m Migrator) RunMigration(ctx context.Context) (err error) {
	err = m.initializeLogger()
	if err != nil {
		return fmt.Errorf("failed to reinitialize logger: %w", err)
	}

	isFinalMigration := IsFinalMigration(ctx)
	slog.Debug("Starting migration", "finalMigration", isFinalMigration)

	startTime := time.Now()
	skipRestore := false
	defer func() {
		err = m.cleanup(ctx, startTime, isFinalMigration, skipRestore, err, recover())
	}()

	err = m.exportModeValidator.Validate(ctx)
	if err != nil {
		return fmt.Errorf("failed to validate export mode: %w", err)
	}

	exporterInfo, err := m.systemInfoProvider.GetExporterSystemInfo(ctx)
	if err != nil {
		return fmt.Errorf("failed to get system-info from exporter: %w", err)
	}
	// An inventory failure must leave the target workloads in their current state.
	skipRestore = exporterInfo.IsMultinode

	resize, err := m.prepareVolumes(ctx, exporterInfo)
	if err != nil {
		return err
	}

	skipRestore = false

	// Classic sources keep mounting all target claims.
	var claimOptions []discovery.QueryOption
	if exporterInfo.IsMultinode && len(m.excludedDogus) > 0 {
		claimOptions = append(claimOptions, discovery.WithoutDogus(m.excludedDogus...))
	}
	return m.runImport(ctx, resize, claimOptions...)
}

// prepareVolumes validates both systems and plans any required changes before stopping the blueprint.
func (m Migrator) prepareVolumes(ctx context.Context, exporterInfo *SystemInfo) (func(context.Context) error, error) {
	importerInfo, err := m.systemInfoProvider.GetImporterSystemInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get system-info from importer: %w", err)
	}

	err = m.systemInfoValidator.Validate(ctx, exporterInfo, importerInfo)
	if err != nil {
		return nil, fmt.Errorf("failed to validate system info: %w", err)
	}

	if !exporterInfo.IsMultinode {
		return func(ctx context.Context) error {
			return m.doguVolumeResizer.ResizeDogusIfNeeded(ctx, exporterInfo.Dogus, importerInfo.Dogus)
		}, nil
	}

	if m.planPVCs == nil {
		return nil, errors.New("missing Multinode PVC planner")
	}

	resize, err := m.planPVCs(ctx, exporterInfo.Resources)
	if err != nil {
		return nil, fmt.Errorf("failed to check PVC capacities: %w", err)
	}

	return resize, nil
}

func (m Migrator) runImport(ctx context.Context, resize func(context.Context) error, claimOptions ...discovery.QueryOption) error {
	err := m.blueprintStopper.StopBlueprint(ctx)
	if err != nil {
		return fmt.Errorf("failed to stop blueprint: %w", err)
	}

	err = resize(ctx)
	if err != nil {
		return fmt.Errorf("failed to resize dogu-volumes: %w", err)
	}

	err = m.doguStopper.StopAll(ctx)
	if err != nil {
		return fmt.Errorf("failed to stop all dogus: %w", err)
	}

	if m.componentController != nil {
		if err := m.componentController.StopAll(ctx); err != nil {
			return fmt.Errorf("failed to stop target components: %w", err)
		}
	}

	if IsFinalMigration(ctx) {
		err = m.maintenanceModeHandler.Enable(ctx)
		if err != nil {
			return fmt.Errorf("failed to enable maintenance mode: %w", err)
		}
	}

	err = m.jobRunner.Run(ctx, claimOptions...)
	if err != nil {
		return fmt.Errorf("failed to run migration job: %w", err)
	}

	return nil
}

func (m Migrator) cleanup(ctx context.Context, startTime time.Time, isFinalMigration, skipRestore bool, runError error, runPanic any) error {
	retError := runError
	if runError != nil {
		slog.Error(fmt.Sprintf("migration failed: %s", runError.Error()))
	}
	if runPanic != nil {
		slog.Error(fmt.Sprintf("migration failed: %s", runPanic))
	}

	if !skipRestore {
		if (runError != nil || runPanic != nil) && isFinalMigration {
			if err := m.maintenanceModeHandler.Disable(ctx); err != nil {
				retError = errors.Join(retError, err)
				slog.Error(fmt.Sprintf("failed to disabled maintenance mode: %v", err))
			}
		}

		if m.componentController != nil {
			restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := m.componentController.StartAll(restoreCtx); err != nil {
				retError = errors.Join(retError, err)
				slog.Error("Failed to restore target components", "error", err)
			}
		}

		if err := m.doguStarter.StartAll(ctx); err != nil {
			retError = errors.Join(retError, err)
			slog.Error(fmt.Sprintf("failed to start all dogus: %s", err.Error()))
		}

		if err := m.blueprintStarter.StartBlueprint(ctx); err != nil {
			retError = errors.Join(retError, err)
			slog.Error(fmt.Sprintf("failed to start blueprint: %s", err.Error()))
		}
	}

	endTime := time.Now()
	if err := m.mailSender.Send(ctx, isFinalMigration, runError, startTime, endTime); err != nil {
		retError = errors.Join(retError, err)
		slog.Error(fmt.Sprintf("failed to send mail: %s", err.Error()))
	}

	// because recover() catches the panic it needs to be rethrown
	if runPanic != nil {
		panic(runPanic)
	}

	return retError
}
