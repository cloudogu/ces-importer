package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestMigrator_RunMigration(t *testing.T) {
	exporterInfo := &SystemInfo{
		Dogus: []Dogu{{Name: "exporter/dogu"}},
	}
	importerInfo := &SystemInfo{
		Dogus: []Dogu{{Name: "importer/dogu"}},
	}

	t.Run("should run and restore workloads after successful Multinode validation", func(t *testing.T) {
		testCtx := context.Background()
		multinodeExporterInfo := &SystemInfo{IsMultinode: true, Dogus: exporterInfo.Dogus}

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(multinodeExporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, nil)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)
		mSystemInfoValidator.EXPECT().Validate(testCtx, multinodeExporterInfo, importerInfo).Return(nil)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)
		var planned, resized bool

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, nil, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)
		runJob := mJobRunner.EXPECT().Run(testCtx).Return(nil)

		componentStopper := NewMockDoguStopper(t)
		stopComponents := componentStopper.EXPECT().StopAll(testCtx).Return(nil)
		componentStarter := NewMockDoguStarter(t)
		startComponents := componentStarter.EXPECT().StartAll(mock.Anything).Return(nil)
		mock.InOrder(stopComponents.Call, runJob.Call, startComponents.Call)

		mDoguStopper := NewMockDoguStopper(t)
		mDoguStopper.EXPECT().StopAll(testCtx).Return(nil)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)
		mBlueprintStopper.EXPECT().StopBlueprint(testCtx).Run(func(context.Context) { require.True(t, planned); require.False(t, resized) }).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			planPVCs: func(context.Context, []discovery.Resource) (func(context.Context) error, error) {
				planned = true
				return func(context.Context) error { resized = true; return nil }, nil
			},
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			componentController: struct {
				DoguStopper
				DoguStarter
			}{componentStopper, componentStarter},
			blueprintStarter: mBlueprintStarter,
			blueprintStopper: mBlueprintStopper,
			initializeLogger: mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)
		require.True(t, resized)

		require.NoError(t, err)
	})

	t.Run("should run final migration", func(t *testing.T) {
		testCtx := context.Background()
		testCtx = SetFinalMigration(testCtx)

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, nil)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)
		mSystemInfoValidator.EXPECT().Validate(testCtx, exporterInfo, importerInfo).Return(nil)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)
		mDoguVolumeResizer.EXPECT().ResizeDogusIfNeeded(testCtx, exporterInfo.Dogus, importerInfo.Dogus).Return(nil)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)
		mMaintenanceModeHandler.EXPECT().Enable(testCtx).Return(nil)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, true, nil, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)
		mJobRunner.EXPECT().Run(testCtx).Return(nil)

		mDoguStopper := NewMockDoguStopper(t)
		mDoguStopper.EXPECT().StopAll(testCtx).Return(nil)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)
		mBlueprintStopper.EXPECT().StopBlueprint(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStopper:       mBlueprintStopper,
			blueprintStarter:       mBlueprintStarter,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.NoError(t, err)
	})

	t.Run("should fail to run delta migration for error initializing log", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(assert.AnError)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)

		mDoguStarter := NewMockDoguStarter(t)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to reinitialize logger:")
	})

	t.Run("should fail to run delta migration for error validating export mode", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(assert.AnError)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStopper:       mBlueprintStopper,
			blueprintStarter:       mBlueprintStarter,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to validate export mode:")
	})

	t.Run("should fail to run delta migration for error in getting exporter system-info", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, assert.AnError)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStopper:       mBlueprintStopper,
			blueprintStarter:       mBlueprintStarter,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to get system-info from exporter:")
	})

	t.Run("should fail to run delta migration for error getting importer system-info", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, assert.AnError)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStarter:       mBlueprintStarter,
			blueprintStopper:       mBlueprintStopper,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to get system-info from importer:")
	})

	t.Run("should fail to run delta migration for error in systemInfoValidator", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, nil)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)
		mSystemInfoValidator.EXPECT().Validate(testCtx, exporterInfo, importerInfo).Return(assert.AnError)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStopper:       mBlueprintStopper,
			blueprintStarter:       mBlueprintStarter,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to validate system info:")
	})

	t.Run("should fail to run delta migration for error in resizing dogu volumes", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, nil)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)
		mSystemInfoValidator.EXPECT().Validate(testCtx, exporterInfo, importerInfo).Return(nil)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)
		mDoguVolumeResizer.EXPECT().ResizeDogusIfNeeded(testCtx, exporterInfo.Dogus, importerInfo.Dogus).Return(assert.AnError)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)
		mBlueprintStopper.EXPECT().StopBlueprint(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStarter:       mBlueprintStarter,
			blueprintStopper:       mBlueprintStopper,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to resize dogu-volumes:")
	})

	t.Run("should fail to run delta migration for error stopping dogus", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, nil)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)
		mSystemInfoValidator.EXPECT().Validate(testCtx, exporterInfo, importerInfo).Return(nil)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)
		mDoguVolumeResizer.EXPECT().ResizeDogusIfNeeded(testCtx, exporterInfo.Dogus, importerInfo.Dogus).Return(nil)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)
		mDoguStopper.EXPECT().StopAll(testCtx).Return(assert.AnError)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)
		mBlueprintStopper.EXPECT().StopBlueprint(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStopper:       mBlueprintStopper,
			blueprintStarter:       mBlueprintStarter,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to stop all dogus:")
	})

	t.Run("should fail to run delta migration for error running job", func(t *testing.T) {
		testCtx := context.Background()

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, nil)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)
		mSystemInfoValidator.EXPECT().Validate(testCtx, exporterInfo, importerInfo).Return(nil)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)
		mDoguVolumeResizer.EXPECT().ResizeDogusIfNeeded(testCtx, exporterInfo.Dogus, importerInfo.Dogus).Return(nil)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)
		mJobRunner.EXPECT().Run(testCtx).Return(assert.AnError)

		mDoguStopper := NewMockDoguStopper(t)
		mDoguStopper.EXPECT().StopAll(testCtx).Return(nil)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)
		mBlueprintStopper.EXPECT().StopBlueprint(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStarter:       mBlueprintStarter,
			blueprintStopper:       mBlueprintStopper,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to run migration job:")
	})

	t.Run("should fail to run final migration for error enabling maintenance-mode", func(t *testing.T) {
		testCtx := context.Background()
		testCtx = SetFinalMigration(testCtx)

		mExportModeValidator := NewMockExportModeValidator(t)
		mExportModeValidator.EXPECT().Validate(testCtx).Return(nil)

		mSystemInfoProvider := NewMockSystemInfoProvider(t)
		mSystemInfoProvider.EXPECT().GetExporterSystemInfo(testCtx).Return(exporterInfo, nil)
		mSystemInfoProvider.EXPECT().GetImporterSystemInfo(testCtx).Return(importerInfo, nil)

		mSystemInfoValidator := NewMockSystemInfoValidator(t)
		mSystemInfoValidator.EXPECT().Validate(testCtx, exporterInfo, importerInfo).Return(nil)

		mDoguVolumeResizer := NewMockDoguVolumeResizer(t)
		mDoguVolumeResizer.EXPECT().ResizeDogusIfNeeded(testCtx, exporterInfo.Dogus, importerInfo.Dogus).Return(nil)

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)
		mMaintenanceModeHandler.EXPECT().Enable(testCtx).Return(assert.AnError)
		mMaintenanceModeHandler.EXPECT().Disable(testCtx).Return(nil)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, true, mock.Anything, mock.Anything, mock.Anything).Return(nil)

		mlogIntializer := NewMockLogInitializerFunc(t)
		mlogIntializer.EXPECT().Execute().Return(nil)

		mJobRunner := NewMockJobRunner(t)

		mDoguStopper := NewMockDoguStopper(t)
		mDoguStopper.EXPECT().StopAll(testCtx).Return(nil)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStopper := NewMockBlueprintStopper(t)
		mBlueprintStopper.EXPECT().StopBlueprint(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			exportModeValidator:    mExportModeValidator,
			systemInfoProvider:     mSystemInfoProvider,
			systemInfoValidator:    mSystemInfoValidator,
			doguVolumeResizer:      mDoguVolumeResizer,
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			jobRunner:              mJobRunner,
			doguStopper:            mDoguStopper,
			doguStarter:            mDoguStarter,
			blueprintStopper:       mBlueprintStopper,
			blueprintStarter:       mBlueprintStarter,
			initializeLogger:       mlogIntializer.Execute,
		}

		err := m.RunMigration(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to enable maintenance mode:")
	})
}

func TestMigrator_cleanup(t *testing.T) {
	t.Run("should log error on final migration with error in disable maintenanceMode", func(t *testing.T) {
		testCtx := context.Background()
		startTime := time.Now()
		runErr := fmt.Errorf("test")

		originalLogger := slog.Default()
		sb := new(strings.Builder)
		testLogger := slog.New(slog.NewTextHandler(sb, nil))
		slog.SetDefault(testLogger)

		defer func() {
			slog.SetDefault(originalLogger)
		}()

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)
		mMaintenanceModeHandler.EXPECT().Disable(testCtx).Return(assert.AnError)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, true, mock.MatchedBy(func(err error) bool { return errors.Is(err, runErr) && errors.Is(err, assert.AnError) }), startTime, mock.Anything).Return(nil)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			doguStarter:            mDoguStarter,
			blueprintStarter:       mBlueprintStarter,
		}

		m.cleanup(testCtx, startTime, true, false, runErr, nil)

		assert.Contains(t, sb.String(), "failed to disabled maintenance mode:")
	})

	t.Run("should log error on delta migration with error in starting dogus", func(t *testing.T) {
		testCtx := context.Background()
		startTime := time.Now()
		runErr := fmt.Errorf("test")

		originalLogger := slog.Default()
		sb := new(strings.Builder)
		testLogger := slog.New(slog.NewTextHandler(sb, nil))
		slog.SetDefault(testLogger)

		defer func() {
			slog.SetDefault(originalLogger)
		}()

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.MatchedBy(func(err error) bool { return errors.Is(err, runErr) && errors.Is(err, assert.AnError) }), startTime, mock.Anything).Return(nil)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(assert.AnError)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			doguStarter:            mDoguStarter,
			blueprintStarter:       mBlueprintStarter,
		}

		m.cleanup(testCtx, startTime, false, false, runErr, nil)

		assert.Contains(t, sb.String(), "failed to start all dogus:")
	})

	t.Run("should log error on delta migration with error in starting blueprints", func(t *testing.T) {
		testCtx := context.Background()
		startTime := time.Now()
		runErr := fmt.Errorf("test")

		originalLogger := slog.Default()
		sb := new(strings.Builder)
		testLogger := slog.New(slog.NewTextHandler(sb, nil))
		slog.SetDefault(testLogger)

		defer func() {
			slog.SetDefault(originalLogger)
		}()

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, mock.MatchedBy(func(err error) bool { return errors.Is(err, runErr) && errors.Is(err, assert.AnError) }), startTime, mock.Anything).Return(nil)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(assert.AnError)

		m := &Migrator{
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			doguStarter:            mDoguStarter,
			blueprintStarter:       mBlueprintStarter,
		}

		m.cleanup(testCtx, startTime, false, false, runErr, nil)

		assert.Contains(t, sb.String(), "failed to start blueprint:")
	})

	t.Run("should log error on delta migration with error in sending mail", func(t *testing.T) {
		testCtx := context.Background()
		startTime := time.Now()
		runErr := fmt.Errorf("test")

		originalLogger := slog.Default()
		sb := new(strings.Builder)
		testLogger := slog.New(slog.NewTextHandler(sb, nil))
		slog.SetDefault(testLogger)

		defer func() {
			slog.SetDefault(originalLogger)
		}()

		mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)

		mMailSender := NewMockMailSender(t)
		mMailSender.EXPECT().Send(testCtx, false, runErr, startTime, mock.Anything).Return(assert.AnError)

		mDoguStarter := NewMockDoguStarter(t)
		mDoguStarter.EXPECT().StartAll(testCtx).Return(nil)

		mBlueprintStarter := NewMockBlueprintStarter(t)
		mBlueprintStarter.EXPECT().StartBlueprint(testCtx).Return(nil)

		m := &Migrator{
			maintenanceModeHandler: mMaintenanceModeHandler,
			mailSender:             mMailSender,
			doguStarter:            mDoguStarter,
			blueprintStarter:       mBlueprintStarter,
		}

		m.cleanup(testCtx, startTime, false, false, runErr, nil)

		assert.Contains(t, sb.String(), "failed to send mail:")
	})
}

func TestNewMigrator(t *testing.T) {
	mExportModeValidator := NewMockExportModeValidator(t)
	mSystemInfoProvider := NewMockSystemInfoProvider(t)
	mSystemInfoValidator := NewMockSystemInfoValidator(t)
	mDoguVolumeResizer := NewMockDoguVolumeResizer(t)
	mMaintenanceModeHandler := NewMockMaintenanceModeHandler(t)
	mMailSender := NewMockMailSender(t)
	mJobRunner := NewMockJobRunner(t)
	mDoguStopper := NewMockDoguStopper(t)
	mDoguStarter := NewMockDoguStarter(t)

	m := NewMigrator(MigratorDependencies{
		ExportModeValidator:    mExportModeValidator,
		SystemInfoProvider:     mSystemInfoProvider,
		SystemInfoValidator:    mSystemInfoValidator,
		DoguVolumeResizer:      mDoguVolumeResizer,
		MaintenanceModeHandler: mMaintenanceModeHandler,
		MailSender:             mMailSender,
		JobRunner:              mJobRunner,
		DoguStopper:            mDoguStopper,
		DoguStarter:            mDoguStarter,
	})

	require.NotNil(t, m)
	assert.Equal(t, mExportModeValidator, m.exportModeValidator)
	assert.Equal(t, mSystemInfoProvider, m.systemInfoProvider)
	assert.Equal(t, mSystemInfoValidator, m.systemInfoValidator)
	assert.Equal(t, mDoguVolumeResizer, m.doguVolumeResizer)
	assert.Equal(t, mMaintenanceModeHandler, m.maintenanceModeHandler)
	assert.Equal(t, mMailSender, m.mailSender)
	assert.Equal(t, mJobRunner, m.jobRunner)
	assert.Equal(t, mDoguStopper, m.doguStopper)
	assert.Equal(t, mDoguStarter, m.doguStarter)
}

func TestMultinodeInventoryFailureLeavesTargetUnchanged(t *testing.T) {
	for _, variant := range []struct {
		name              string
		final             bool
		importerInfoError error
		wantError         string
	}{
		{name: "test migration with inventory failure", wantError: "failed to validate system info"},
		{name: "final migration with inventory failure", final: true, wantError: "failed to validate system info"},
		{name: "final migration with target system-info failure", final: true, importerInfoError: assert.AnError, wantError: "failed to get system-info from importer"},
	} {
		t.Run(variant.name, func(t *testing.T) {
			ctx := t.Context()
			if variant.final {
				ctx = SetFinalMigration(ctx)
			}

			source := &SystemInfo{IsMultinode: true}
			target := &SystemInfo{}
			exportMode := NewMockExportModeValidator(t)
			exportMode.EXPECT().Validate(ctx).Return(nil)
			provider := NewMockSystemInfoProvider(t)
			provider.EXPECT().GetExporterSystemInfo(ctx).Return(source, nil)
			provider.EXPECT().GetImporterSystemInfo(ctx).Return(target, variant.importerInfoError)
			validator := NewMockSystemInfoValidator(t)
			if variant.importerInfoError == nil {
				validator.EXPECT().Validate(ctx, source, target).Return(assert.AnError)
			}
			mailSender := NewMockMailSender(t)
			mailSender.EXPECT().Send(ctx, variant.final, mock.Anything, mock.Anything, mock.Anything).Return(nil)
			blueprintStopper := NewMockBlueprintStopper(t)
			doguStopper := NewMockDoguStopper(t)
			resizer := NewMockDoguVolumeResizer(t)
			jobRunner := NewMockJobRunner(t)

			m := NewMigrator(MigratorDependencies{
				ExportModeValidator: exportMode,
				SystemInfoProvider:  provider,
				SystemInfoValidator: validator,
				BlueprintStopper:    blueprintStopper,
				DoguStopper:         doguStopper,
				ComponentController: struct {
					DoguStopper
					DoguStarter
				}{NewMockDoguStopper(t), NewMockDoguStarter(t)},
				DoguVolumeResizer:      resizer,
				JobRunner:              jobRunner,
				DoguStarter:            NewMockDoguStarter(t),
				BlueprintStarter:       NewMockBlueprintStarter(t),
				MaintenanceModeHandler: NewMockMaintenanceModeHandler(t),
				MailSender:             mailSender,
				LogInitializerFunc:     func() error { return nil },
			})

			err := m.RunMigration(ctx)
			require.ErrorIs(t, err, assert.AnError)
			require.ErrorContains(t, err, variant.wantError)
			blueprintStopper.AssertNotCalled(t, "StopBlueprint", ctx)
			doguStopper.AssertNotCalled(t, "StopAll", ctx)
			resizer.AssertNotCalled(t, "ResizeDogusIfNeeded", ctx, mock.Anything, mock.Anything)
			jobRunner.AssertNotCalled(t, "Run", ctx)
		})
	}
}

func TestPrepareFailureDoesNotChangeTarget(t *testing.T) {
	ctx := t.Context()
	source := &SystemInfo{IsMultinode: true}
	target := &SystemInfo{}
	provider := NewMockSystemInfoProvider(t)
	provider.EXPECT().GetExporterSystemInfo(ctx).Return(source, nil)
	provider.EXPECT().GetImporterSystemInfo(ctx).Return(target, nil)
	validator := NewMockSystemInfoValidator(t)
	validated := false
	validator.EXPECT().Validate(ctx, source, target).Run(func(context.Context, *SystemInfo, *SystemInfo) { validated = true }).Return(nil)
	mail := NewMockMailSender(t)
	mail.EXPECT().Send(mock.Anything, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	runner := NewMigrator(MigratorDependencies{
		LogInitializerFunc: func() error { return nil },
		SystemInfoProvider: provider, SystemInfoValidator: validator, MailSender: mail,
		PreparePlan: func(context.Context, *SystemInfo, *SystemInfo) (*Plan, error) {
			require.True(t, validated)
			return nil, errors.New("inactive")
		},
	})
	require.ErrorContains(t, runner.RunMigration(ctx), "inactive")
}

func TestRunMigrationUsesV2PlanAndChecksPVCCapacity(t *testing.T) {
	ctx := t.Context()
	source := &SystemInfo{IsMultinode: true, Resources: []discovery.Resource{{Version: "1.2.3"}}}
	target := &SystemInfo{}
	provider := NewMockSystemInfoProvider(t)
	provider.EXPECT().GetExporterSystemInfo(ctx).Return(source, nil)
	provider.EXPECT().GetImporterSystemInfo(ctx).Return(target, nil)
	validator := NewMockSystemInfoValidator(t)
	validator.EXPECT().Validate(ctx, source, target).Return(nil)

	doguStarter := NewMockDoguStarter(t)
	doguStopper := NewMockDoguStopper(t)
	planTarget := struct {
		DoguStarter
		DoguStopper
	}{DoguStarter: doguStarter, DoguStopper: doguStopper}
	plan := &Plan{Target: planTarget}
	planContext := mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(planKey{}) == plan })
	doguStop := doguStopper.EXPECT().StopAll(planContext).Return(nil)
	doguStart := doguStarter.EXPECT().StartAll(planContext).Return(nil)
	blueprintStopper := NewMockBlueprintStopper(t)
	blueprintStop := blueprintStopper.EXPECT().StopBlueprint(planContext).Return(nil)
	blueprintStarter := NewMockBlueprintStarter(t)
	blueprintStart := blueprintStarter.EXPECT().StartBlueprint(planContext).Return(nil)
	mail := NewMockMailSender(t)
	mail.EXPECT().Send(planContext, false, nil, mock.Anything, mock.Anything).Return(nil)

	var steps []string
	blueprintStop.Run(func(context.Context) { steps = append(steps, "stop blueprint") })
	mock.InOrder(blueprintStop.Call, doguStop.Call, doguStart.Call, blueprintStart.Call)
	err := NewMigrator(MigratorDependencies{
		LogInitializerFunc:  func() error { return nil },
		SystemInfoProvider:  provider,
		SystemInfoValidator: validator,
		PreparePlan: func(_ context.Context, exporterInfo, importerInfo *SystemInfo) (*Plan, error) {
			require.Same(t, source, exporterInfo)
			require.Same(t, target, importerInfo)
			steps = append(steps, "prepare transfer")
			return plan, nil
		},
		PlanPVCs: func(_ context.Context, resources []discovery.Resource) (func(context.Context) error, error) {
			require.Equal(t, source.Resources, resources)
			steps = append(steps, "check capacity")
			return func(context.Context) error {
				steps = append(steps, "resize")
				return nil
			}, nil
		},
		BlueprintStopper: blueprintStopper,
		BlueprintStarter: blueprintStarter,
		JobRunner: jobRunnerFunc(func(ctx context.Context, _ ...discovery.QueryOption) error {
			require.Same(t, plan, ctx.Value(planKey{}))
			steps = append(steps, "run job")
			return nil
		}),
		MailSender: mail,
	}).RunMigration(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"prepare transfer", "check capacity", "stop blueprint", "resize", "run job"}, steps)
}

func TestMultinodePVCFailure(t *testing.T) {
	for _, final := range []bool{false, true} {
		for _, phase := range []string{"missing planner", "check", "resize"} {
			t.Run(fmt.Sprintf("%s/final=%t", phase, final), func(t *testing.T) {
				ctx := t.Context()
				if final {
					ctx = SetFinalMigration(ctx)
				}
				source := &SystemInfo{IsMultinode: true, Resources: []discovery.Resource{{Version: "1.2.3"}}}
				target := &SystemInfo{}
				exportMode := NewMockExportModeValidator(t)
				exportMode.EXPECT().Validate(ctx).Return(nil)
				provider := NewMockSystemInfoProvider(t)
				provider.EXPECT().GetExporterSystemInfo(ctx).Return(source, nil)
				provider.EXPECT().GetImporterSystemInfo(ctx).Return(target, nil)
				validator := NewMockSystemInfoValidator(t)
				validated := false
				validator.EXPECT().Validate(ctx, source, target).Run(func(context.Context, *SystemInfo, *SystemInfo) { validated = true }).Return(nil)
				stop := NewMockBlueprintStopper(t)
				start := NewMockBlueprintStarter(t)
				dogus := NewMockDoguStarter(t)
				maintenance := NewMockMaintenanceModeHandler(t)
				mail := NewMockMailSender(t)
				mail.EXPECT().Send(ctx, final, mock.Anything, mock.Anything, mock.Anything).Return(nil)
				var planner PVCPlanner
				stopped := false
				if phase != "missing planner" {
					planner = func(_ context.Context, resources []discovery.Resource) (func(context.Context) error, error) {
						require.True(t, validated)
						require.False(t, stopped)
						require.Equal(t, source.Resources, resources)
						if phase == "check" {
							return nil, assert.AnError
						}
						return func(context.Context) error {
							require.True(t, stopped)
							return assert.AnError
						}, nil
					}
				}
				if phase == "resize" {
					stop.EXPECT().StopBlueprint(ctx).Run(func(context.Context) { stopped = true }).Return(nil)
					start.EXPECT().StartBlueprint(ctx).Return(nil)
					dogus.EXPECT().StartAll(ctx).Return(nil)
					if final {
						maintenance.EXPECT().Disable(ctx).Return(nil)
					}
				}
				m := NewMigrator(MigratorDependencies{
					LogInitializerFunc:     func() error { return nil },
					ExportModeValidator:    exportMode,
					SystemInfoProvider:     provider,
					SystemInfoValidator:    validator,
					PlanPVCs:               planner,
					BlueprintStopper:       stop,
					BlueprintStarter:       start,
					DoguStopper:            NewMockDoguStopper(t),
					DoguStarter:            dogus,
					JobRunner:              NewMockJobRunner(t),
					MaintenanceModeHandler: maintenance,
					MailSender:             mail,
				})
				err := m.RunMigration(ctx)
				if phase == "missing planner" {
					require.ErrorContains(t, err, "missing Multinode PVC planner")
				} else {
					require.ErrorIs(t, err, assert.AnError)
				}
			})
		}
	}
}

// TestExcludedDogusReachTheImportJob runs the real job creation: the missing PVC
// of an excluded dogu only fails the job of a Classic source.
func TestExcludedDogusReachTheImportJob(t *testing.T) {
	for _, multinode := range []bool{true, false} {
		t.Run(fmt.Sprintf("multinode=%t", multinode), func(t *testing.T) {
			ctx := t.Context()
			source, target := &SystemInfo{IsMultinode: multinode}, &SystemInfo{}
			jobs := testMountJobProvider(newTargetReader(t, targetV3Dogu("excluded", "missing-data")), "/target-data")

			exportMode := NewMockExportModeValidator(t)
			exportMode.EXPECT().Validate(ctx).Return(nil)
			provider := NewMockSystemInfoProvider(t)
			provider.EXPECT().GetExporterSystemInfo(ctx).Return(source, nil)
			provider.EXPECT().GetImporterSystemInfo(ctx).Return(target, nil)
			validator := NewMockSystemInfoValidator(t)
			validator.EXPECT().Validate(ctx, source, target).Return(nil)
			stop, start := NewMockBlueprintStopper(t), NewMockBlueprintStarter(t)
			stop.EXPECT().StopBlueprint(ctx).Return(nil)
			start.EXPECT().StartBlueprint(ctx).Return(nil)
			doguStopper, doguStarter := NewMockDoguStopper(t), NewMockDoguStarter(t)
			doguStopper.EXPECT().StopAll(ctx).Return(nil)
			doguStarter.EXPECT().StartAll(ctx).Return(nil)
			mail := NewMockMailSender(t)
			mail.EXPECT().Send(ctx, false, mock.Anything, mock.Anything, mock.Anything).Return(nil)
			resizer := NewMockDoguVolumeResizer(t)
			if !multinode {
				resizer.EXPECT().ResizeDogusIfNeeded(ctx, source.Dogus, target.Dogus).Return(nil)
			}

			err := NewMigrator(MigratorDependencies{
				ExcludedDogus: []string{"official/excluded"},
				PlanPVCs: func(context.Context, []discovery.Resource) (func(context.Context) error, error) {
					return func(context.Context) error { return nil }, nil
				},
				LogInitializerFunc:  func() error { return nil },
				ExportModeValidator: exportMode,
				SystemInfoProvider:  provider,
				SystemInfoValidator: validator,
				DoguVolumeResizer:   resizer,
				BlueprintStopper:    stop,
				BlueprintStarter:    start,
				DoguStopper:         doguStopper,
				DoguStarter:         doguStarter,
				JobRunner: jobRunnerFunc(func(ctx context.Context, opts ...discovery.QueryOption) error {
					_, err := jobs.createImportJob(ctx, opts...)
					return err
				}),
				MaintenanceModeHandler: NewMockMaintenanceModeHandler(t),
				MailSender:             mail,
			}).RunMigration(ctx)

			if multinode {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "missing-data")
			}
		})
	}
}

// jobRunnerFunc adapts a function to JobRunner.
type jobRunnerFunc func(context.Context, ...discovery.QueryOption) error

func (f jobRunnerFunc) Run(ctx context.Context, opts ...discovery.QueryOption) error {
	return f(ctx, opts...)
}
