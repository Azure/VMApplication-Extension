// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package packageregistry

import (
	"encoding/json"
	"os"
	"path"
	"time"

	"github.com/Azure/azure-extension-platform/pkg/constants"
	"github.com/Azure/azure-extension-platform/pkg/handlerenv"
	"github.com/Azure/azure-extension-platform/pkg/lockedfile"
	"github.com/Azure/azure-extension-platform/pkg/logging"
)

const (
	lockFileName                                             = "VMApp.lockfile"
	localApplicationRegistryBackupFileName                   = "applicationRegistry.backup"
	LocalApplicationRegistryFileName                         = "applicationRegistry.active"
	localApplicationRegistryFileDefaultTimeout time.Duration = 30 * time.Minute
)

type ActionEnum int
type RebootBehaviorEnum int

const (
	NoAction ActionEnum = iota
	Install
	Update
	Remove
	RemoveForUpdate
	Failed
	Skipped
	// cleanup happens when a VMApp was previously skipped due to failure of an operation with lower order
	// and the VMApp has been subsequently removed from the VM/VMSS application profile
	// we need not call the remove command
	Cleanup
	// RetryRemove and RetryInstall are the remove/install phases of a retry custom
	// action (see RetryActionName). They behave like RemoveForUpdate/Install
	// respectively, but are tracked separately so retry-specific policy and status
	// reporting can be applied. New values must always be appended here, never
	// inserted, since ActionEnum is persisted as a plain integer in the on-disk
	// application registry.
	RetryRemove
	RetryInstall
)

const (
	None RebootBehaviorEnum = iota
	Rerun
)

const defaultConfigFileNameSuffix = "_config"

func (act ActionEnum) ToString() string {
	switch act {
	case NoAction:
		return "NoAction"
	case Install:
		return "Install"
	case Update:
		return "Update"
	case Remove:
		return "Remove"
	case RemoveForUpdate:
		return "RemoveForUpdate"
	case Failed:
		return "Failed"
	case Skipped:
		return "Skipped"
	case Cleanup:
		return "Cleanup"
	case RetryRemove:
		return "RetryRemove"
	case RetryInstall:
		return "RetryInstall"
	default:
		return "UnknownAction"
	}
}

func (behavior RebootBehaviorEnum) ToString() string {
	switch behavior {
	case None:
		return "None"
	case Rerun:
		return "Rerun"
	default:
		return "UnknownBehavior"
	}
}

// defines a map between the application name and the other properties of the application
type CurrentPackageRegistry map[string]*VMAppPackageCurrent

type DesiredPackageRegistry map[string]*VMAppPackageIncoming

type VMAppPackageCurrentCollection []*VMAppPackageCurrent

type VMAppPackageCurrent struct {
	ApplicationName        string             `json:"applicationName"`
	Version                string             `json:"version"`
	InstallCommand         string             `json:"install"`
	RemoveCommand          string             `json:"remove"`
	UpdateCommand          string             `json:"update"`
	DirectDownloadOnly     bool               `json:"directOnly"`
	ConfigExists           bool               `json:"configExists"`
	OngoingOperation       ActionEnum         `json:"ongoingOperation"`
	DownloadDir            string             `json:"downloadDir"`
	PackageFileName        string             `json:"packageFileName"`
	ConfigFileName         string             `json:"configFileName"`
	IsDeleted              bool               `json:"isDeleted"`
	PackageFileMD5Checksum []byte             `json:"packageFileMD5Checksum"`
	ConfigFileMD5Checksum  []byte             `json:"configFileMD5Checksum"`
	Result                 string             `json:"result"`
	RebootBehavior         RebootBehaviorEnum `json:"rebootBehavior"`
	NumRebootsOccurred     int                `json:"numRebootsOccurred"`
	UseStrictVersioning    bool               `json:"useStrictVersioning"`
	// LastRetryTickCount is the TickCount of the most recently fully-handled retry
	// custom action (see RetryActionName) for this application. It provides replay
	// protection: a retry request whose TickCount is not greater than this value has
	// already been handled and must not be executed again.
	LastRetryTickCount uint64 `json:"lastRetryTickCount,omitempty"`
	// RetryPlaceholder marks an entry that exists only to durably remember
	// LastRetryTickCount for an application that was targeted by a retry request while
	// not actually installed (or no longer installed). Such entries are not real
	// installed applications: they must be excluded from status reporting's
	// CurrentState and must not be treated as installed by normal lifecycle planning.
	RetryPlaceholder bool `json:"retryPlaceholder,omitempty"`
}

func (vmAppPackageCurrent *VMAppPackageCurrent) GetWorkingDirectory(environment *handlerenv.HandlerEnvironment) string {
	return path.Join(environment.DataFolder, vmAppPackageCurrent.ApplicationName, vmAppPackageCurrent.Version)
}

type VMAppPackageIncomingCollection []*VMAppPackageIncoming

type VMAppPackageIncoming struct {
	ApplicationName                 string             `json:"applicationName"`
	Version                         string             `json:"version"`
	InstallCommand                  string             `json:"install"`
	RemoveCommand                   string             `json:"remove"`
	UpdateCommand                   string             `json:"update"`
	DirectDownloadOnly              bool               `json:"directOnly"`
	Order                           *int               `json:"order"`
	ConfigExists                    bool               `json:"configExists"`
	PackageFileName                 string             `json:"packageFileName"`
	ConfigFileName                  string             `json:"configFileName"`
	IsDeleted                       bool               `json:"isDeleted"`
	TreatFailureAsDeploymentFailure bool               `json:"treatFailureAsDeploymentFailure"`
	RebootBehavior                  RebootBehaviorEnum `json:"rebootBehavior"`
	// Use version-filtered package and config downloads only when versioned metadata
	// resolution succeeds. Unversioned metadata, including fallback, uses unversioned downloads.
	UseStrictVersioning bool `json:"useStrictVersioning"`
}

type IPackageRegistry interface {
	GetExistingPackages() (CurrentPackageRegistry, error)
	WriteToDisk(packageRegistry CurrentPackageRegistry) error
	Close() error
}

type PackageRegistry struct {
	handlerEnv *handlerenv.HandlerEnvironment
	lockedFile lockedfile.ILockedFile
	logger     *logging.ExtensionLogger
}

// Keep the PackageRegistry object alive as long as the package registry is being accessed to lock it
// Call PackageRegistry.Close() to release locks on the registry file
func New(extLogger *logging.ExtensionLogger, handlerEnv *handlerenv.HandlerEnvironment, fileLockTimeout time.Duration) (IPackageRegistry, error) {
	appRegistryFilePath := path.Join(handlerEnv.ConfigFolder, lockFileName)
	fileLock, err := lockedfile.New(appRegistryFilePath, fileLockTimeout)
	if err != nil {
		return nil, err
	}

	return &PackageRegistry{handlerEnv: handlerEnv, lockedFile: fileLock, logger: extLogger}, nil
}

// Closes the file handle, renders the object of the class PackageRegistry unusable
func (self *PackageRegistry) Close() error {
	return self.lockedFile.Close()
}

func (self *PackageRegistry) GetExistingPackages() (CurrentPackageRegistry, error) {
	var currentPackageRegistry CurrentPackageRegistry
	currentPackageRegistry = nil
	localApplicationRegistryFilePath := self.getLocalApplicationRegistryFilePath()

	vmAppPackageCurrentCollection := VMAppPackageCurrentCollection{}
	_, err := os.Stat(localApplicationRegistryFilePath)
	if err == nil {
		// The file exists
		fileBytes, err := os.ReadFile(localApplicationRegistryFilePath)
		if err != nil {
			return currentPackageRegistry, err
		}

		if len(fileBytes) > 0 {
			err = json.Unmarshal(fileBytes, &vmAppPackageCurrentCollection)
			if err != nil {
				return currentPackageRegistry, err
			}
		}
	} else if !os.IsNotExist(err) {
		self.logger.Info("Package registry file %v does not exist. Creating it.", localApplicationRegistryFilePath)
		return currentPackageRegistry, err
	}

	self.logger.Info("Read package registry file %v with %v entries", localApplicationRegistryFilePath, len(vmAppPackageCurrentCollection))
	currentPackageRegistry = make(CurrentPackageRegistry)
	err = currentPackageRegistry.Populate(vmAppPackageCurrentCollection)
	return currentPackageRegistry, err
}

func (self *PackageRegistry) WriteToDisk(packageRegistry CurrentPackageRegistry) error {
	regFile := self.getLocalApplicationRegistryFilePath()
	regFileBackup := self.getLocalApplicationRegistryBackupFilePath()
	var doesBackupFileExist = false
	err := os.Rename(regFile, regFileBackup)
	if err != nil {
		if !os.IsNotExist(err) {
			// return on errors other than source file does not exist for os.Rename operation
			return err
		}
	} else {
		doesBackupFileExist = true
	}

	vmAppPackageCurrentCollection := packageRegistry.GetPackageCollection()
	bytes, err := json.Marshal(vmAppPackageCurrentCollection)
	if err != nil {
		return err
	}

	err = os.WriteFile(regFile, bytes, constants.FilePermissions_UserOnly_ReadWrite)
	self.logger.Info("Wrote package registry to %v", regFile)

	if doesBackupFileExist {
		return os.Remove(regFileBackup)
	} else {
		return err
	}
}

func (self *PackageRegistry) getLocalApplicationRegistryFilePath() string {
	return path.Join(self.handlerEnv.ConfigFolder, LocalApplicationRegistryFileName)
}

func (self *PackageRegistry) getLocalApplicationRegistryBackupFilePath() string {
	return path.Join(self.handlerEnv.ConfigFolder, localApplicationRegistryBackupFileName)
}
