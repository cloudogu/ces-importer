package sync

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	doguCommons "github.com/cloudogu/ces-commons-lib/dogu"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/cloudogu/ces-importer/migration"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"slices"
	"sync"
)

var (
	subDirsToIgnore = []string{"lost+found", "_private"}
)

type exportDoguApiClient interface {
	GetExportDogu(ctx context.Context) (*migration.DoguExport, error)
	SetExportDogu(ctx context.Context, doguName string) (*migration.DoguExport, error)
}

type systemInfoProvider interface {
	GetSystemInfo(ctx context.Context) (systemInfo *migration.SystemInfo, err error)
}

// RsyncSyncer allows copying data from a remote host.
type RsyncSyncer struct {
	host                string
	user                string
	privateKeyPath      string
	makeCommand         commandMaker
	exportModeApiClient exportDoguApiClient
	systemInfoProvider  systemInfoProvider
	excludePattern      []configuration.ExcludePattern
	doguVolumeBasePath  string
	excludedDogus       []string
	checksumDogus       []string
	verbose             bool
}

// NewRsyncSyncer creates a new RsyncSyncer instance.
func NewRsyncSyncer(host string, user string, privateKeyPath string, client exportDoguApiClient, provider systemInfoProvider, excludePattern []configuration.ExcludePattern, doguVolumeBasePath string, excludedDogus, checksumDogus []string, verbose bool) *RsyncSyncer {
	commandMaker := func(name string, arg ...string) command {
		return exec.Command(name, arg...)
	}
	return &RsyncSyncer{
		host:                host,
		user:                user,
		privateKeyPath:      privateKeyPath,
		makeCommand:         commandMaker,
		exportModeApiClient: client,
		systemInfoProvider:  provider,
		excludePattern:      excludePattern,
		doguVolumeBasePath:  doguVolumeBasePath,
		excludedDogus:       excludedDogus,
		checksumDogus:       checksumDogus,
		verbose:             verbose,
	}
}

type commandMaker func(name string, arg ...string) command

type command interface {
	StdoutPipe() (io.ReadCloser, error)
	StderrPipe() (io.ReadCloser, error)
	Start() error
	Wait() error
	String() string
}

// SyncData gets the exporting systems system info and synchronizes the volume data of every dogu
// errors are collected and returned
func (rs *RsyncSyncer) SyncData(ctx context.Context) error {
	var result error

	systemInfo, err := rs.systemInfoProvider.GetSystemInfo(ctx)
	if err != nil {
		return fmt.Errorf("failed to fetch exporter system info: %w", err)
	}

	// map exclude patterns to dogu name for easy retrieval
	excludeMap := make(map[string][]string)
	for _, p := range rs.excludePattern {
		excludeMap[p.DoguName] = append(excludeMap[p.DoguName], p.Pattern...)
	}

	excludedDoguNames := rs.getExcludedDoguNames()
	checksumDoguNames := getSimpleDoguNames(rs.checksumDogus)

	// sync data for every dogu
	for _, dogu := range systemInfo.Dogus {
		qualifiedDoguName, err := doguCommons.QualifiedNameFromString(dogu.Name)
		if err != nil {
			slog.Error(fmt.Sprintf("failed to get qualified dogu name from dogu %s: %v", dogu.Name, err))
			result = errors.Join(result, fmt.Errorf("failed to get qualified dogu name from dogu %s: %w", dogu.Name, err))
			continue
		}
		isExcluded := slices.Contains(excludedDoguNames, qualifiedDoguName.SimpleName.String())
		if isExcluded {
			slog.Debug(fmt.Sprintf("Not syncing dogu %s as it is not available in multinode environments or was excluded by configuration", dogu.Name))
			continue
		}

		slog.Info("Starting sync for dogu", "doguName", dogu.Name)
		// set the current dogu as export dogu in exporter
		doguExport, err := rs.exportModeApiClient.SetExportDogu(ctx, string(qualifiedDoguName.SimpleName))
		if err != nil {
			slog.Error(fmt.Sprintf("failed to set dogu %s as export dogu: %v", dogu.Name, err))
			result = errors.Join(result, fmt.Errorf("failed to set dogu %s as export dogu: %w", dogu.Name, err))
			continue
		}

		// exclude pattern might be an empty string
		excludePattern := excludeMap[dogu.Name]
		useChecksum := slices.Contains(checksumDoguNames, qualifiedDoguName.SimpleName.String())
		// default is /data/{doguName}

		doguImportDir := path.Join(rs.doguVolumeBasePath, string(qualifiedDoguName.SimpleName))
		subDirs, err := getSubDirs(doguImportDir)
		if err != nil {
			slog.Error(fmt.Sprintf("failed to get subDirs for dogu %s: %v", dogu.Name, err))
			result = errors.Join(result, fmt.Errorf("failed to get subDirs for dogu %s: %w", dogu.Name, err))
			continue
		}

		for _, subDir := range subDirs {
			importerDestination := path.Join(doguImportDir, subDir)

			// Ensure the exporter path ends with a separator for rsync
			exporterSourcePath := path.Clean(path.Join(doguExport.VolumePath, subDir)) + "/"

			if err := rs.SyncDoguDir(ctx, doguExport.ExporterPort, exporterSourcePath, importerDestination, excludePattern, useChecksum); err != nil {
				slog.Error(fmt.Sprintf("failed to sync source %s to destination %s: %v", exporterSourcePath, importerDestination, err))
				result = errors.Join(result, fmt.Errorf("failed to sync source %s to destination %s: %w", exporterSourcePath, importerDestination, err))
			}
		}

		slog.Info("Syncing for dogu finished", "doguName", dogu.Name)
	}
	return result
}

// getExcludedDoguNames gets the list of excluded dogu names without the namespace
func (rs *RsyncSyncer) getExcludedDoguNames() []string {
	return getSimpleDoguNames(rs.excludedDogus)
}

func getSimpleDoguNames(doguNames []string) []string {
	simpleNames := make([]string, len(doguNames))
	for i, doguName := range doguNames {
		qualifiedName, err := doguCommons.QualifiedNameFromString(doguName)
		if err == nil {
			simpleNames[i] = qualifiedName.SimpleName.String()
		} else {
			simpleNames[i] = doguName
		}
	}
	return simpleNames
}

// SyncDoguDir copies dogu volume data from a remote Cloudogu EcoSystem instance.
func (rs *RsyncSyncer) SyncDoguDir(_ context.Context, port int, source, destination string, excludePatterns []string, useChecksum bool) error {

	// Define the rsync command and arguments
	args := rs.buildRSyncArgs(port, source, destination, excludePatterns, useChecksum)
	cmd := rs.makeCommand("rsync", args...)

	slog.Debug(fmt.Sprintf("executing rsync command: %s", cmd.String()))

	// Get stdout and stderr pipes
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("error creating stdout pipe: %w", err)
	}

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("error creating stderr pipe: %w", err)
	}

	// Start the rsync process
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("error starting rsync: %w", err)
	}

	slog.Info("started rsync")

	// Create a channel to signal when output is complete
	var wg sync.WaitGroup
	// waitGroup for 2 output channels
	wg.Add(2)
	// Function to read and print output in real-time
	go func() {
		scanner := bufio.NewScanner(stdoutPipe)
		for scanner.Scan() {
			slog.Info(scanner.Text()) // Print real-time stdout
		}
		wg.Done()
	}()

	// Function to read and print errors in real-time
	go func() {
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			slog.Error(scanner.Text()) // Print real-time stderr
		}
		wg.Done()
	}()

	// Wait for both output streams to complete
	wg.Wait()
	// Wait for rsync to finish
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("rsync exited with error: %w", err)
	}
	return nil
}

// buildRSyncArgs builds the arguments for the rsync command based on the given parameters
func (rs *RsyncSyncer) buildRSyncArgs(port int, source, destination string, excludePatterns []string, useChecksum bool) []string {
	var args []string
	// archive mode
	// verbose
	// human-readable sizes
	// compress file data during transfer
	if rs.verbose {
		args = append(args, "-avhz")
	} else {
		args = append(args, "-ahz")
	}

	// delete extraneous files from dest dirs
	args = append(args, "--delete")

	if useChecksum {
		// detect changed files by content instead of only size and mtime
		args = append(args, "--checksum")
	}

	// turn sequences of nulls into sparse blocks
	args = append(args, "--sparse")

	// print some file-transfer stats
	args = append(args, "--stats")

	// exclude pattern
	args = append(args, "--delete-excluded")
	for _, pattern := range excludePatterns {
		args = append(args, "--exclude="+pattern)
	}

	// ssh options
	args = append(args, "-e")
	args = append(args, fmt.Sprintf("ssh -p %d -l %s -i %s -o StrictHostKeyChecking=no -o BatchMode=yes", port, rs.user, rs.privateKeyPath))

	// source with host
	args = append(args, fmt.Sprintf("%s:%s", rs.host, source))

	// destination path
	args = append(args, destination)
	return args
}

func getSubDirs(importDestDir string) ([]string, error) {
	result := make([]string, 0)

	entries, err := os.ReadDir(importDestDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, nil
		}
		return result, fmt.Errorf("error reading dest-dir: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() && !slices.Contains(subDirsToIgnore, entry.Name()) {
			result = append(result, entry.Name())
		}
	}

	slog.Debug("found subdirs for", "dir", importDestDir, "subdirs", result)

	return result, nil
}

type SelectEndpoint func(context.Context, migration.Export) (int, error)

func (rs *RsyncSyncer) SyncPlan(ctx context.Context, plan migration.Plan, selectEndpoint SelectEndpoint) error {
	for _, transfer := range plan.Transfers {
		if err := rs.syncPVC(ctx, transfer, selectEndpoint); err != nil {
			return fmt.Errorf("%s %s PVC %s endpoint %s: %w", transfer.OwnerType, transfer.OwnerName, transfer.PVCName, transfer.EndpointID, err)
		}
	}
	return nil
}

func (rs *RsyncSyncer) syncPVC(ctx context.Context, t migration.Transfer, selectEndpoint SelectEndpoint) error {
	if _, err := os.Stat(t.Mount); err != nil {
		return err
	}
	dirs, err := getSubDirs(t.Mount)
	if err != nil {
		return err
	}
	if len(dirs) == 0 {
		slog.Info("Skipping PVC without eligible target directories", "owner", t.OwnerName, "pvc", t.PVCName)
		return nil
	}
	var patterns []string
	for _, exclude := range rs.excludePattern {
		if t.DoguName != "" && path.Base(exclude.DoguName) == path.Base(t.DoguName) {
			patterns = append(patterns, exclude.Pattern...)
		}
	}
	checksum := t.DoguName != "" && slices.Contains(getSimpleDoguNames(rs.checksumDogus), path.Base(t.DoguName))
	port, err := selectEndpoint(ctx, t.Export)
	if err != nil {
		return fmt.Errorf("select endpoint: %w", err)
	}
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := rs.SyncDoguDir(ctx, port, path.Join(t.SourcePath, dir)+"/", path.Join(t.Mount, dir), patterns, checksum); err != nil {
			return fmt.Errorf("sync directory %s: %w", dir, err)
		}
	}
	return nil
}
