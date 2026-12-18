// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Azure/VMApplication-Extension/internal/actionplan"
	"github.com/Azure/VMApplication-Extension/internal/extdeserialization"
	"github.com/Azure/VMApplication-Extension/pkg/utils"

	"github.com/Azure/VMApplication-Extension/internal/hostgacommunicator"
	"github.com/Azure/VMApplication-Extension/internal/packageregistry"
	"github.com/Azure/azure-extension-platform/pkg/constants"
	"github.com/Azure/azure-extension-platform/pkg/extensionevents"
	"github.com/Azure/azure-extension-platform/pkg/handlerenv"
	"github.com/Azure/azure-extension-platform/pkg/lockedfile"
	"github.com/Azure/azure-extension-platform/pkg/logging"
	handlersettings "github.com/Azure/azure-extension-platform/pkg/settings"
	"github.com/Azure/azure-extension-platform/pkg/status"
	"github.com/Azure/azure-extension-platform/vmextension"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// implements IHostGaCommunicator
type NoopHostGaCommunicator struct {
	MetadataToReturn    *hostgacommunicator.VMAppMetadata
	PackageFileNameUsed string
	ConfigFileNameUsed  string
}

func (communicator *NoopHostGaCommunicator) DownloadPackage(el *logging.ExtensionLogger, appName string, version string, dst string, useStrictVersioning bool) error {
	communicator.PackageFileNameUsed = dst
	return nil
}
func (communicator *NoopHostGaCommunicator) DownloadConfig(el *logging.ExtensionLogger, appName string, version string, dst string, useStrictVersioning bool) error {
	communicator.ConfigFileNameUsed = dst
	return nil
}
func (communicator *NoopHostGaCommunicator) GetVMAppInfo(el *logging.ExtensionLogger, appName string, version string) (*hostgacommunicator.VMAppMetadata, error) {
	return communicator.MetadataToReturn, nil
}

func (communicator *NoopHostGaCommunicator) SetupVMAppInfo(appName string, version string, operation string) {
	communicator.MetadataToReturn = &hostgacommunicator.VMAppMetadata{
		ApplicationName:    appName,
		DirectDownloadOnly: false,
		InstallCommand:     "",
		RemoveCommand:      "",
		UpdateCommand:      "",
		Version:            version,
	}
}

var noopHostGaCommunicator = new(NoopHostGaCommunicator)

var currentSequenceNumber uint

func nopLog() *logging.ExtensionLogger {
	return logging.New(nil)
}

var maintestdir string

func setupTest(t *testing.T) {
	testdir, err := os.MkdirTemp("", "maintest")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}

	err = os.MkdirAll(testdir, constants.FilePermissions_UserOnly_ReadWriteExecute)
	if err != nil {
		t.Fatalf("Failed to create test dir: %v", err)
	}

	setSequenceNumberFunc = func(extName, extVersion string, seqNo uint) error {
		currentSequenceNumber = seqNo
		return nil
	}

	maintestdir = testdir

	t.Cleanup(func() {
		os.RemoveAll(maintestdir)
	})
}

func Test_settingsFailToInit(t *testing.T) {
	setupTest(t)
	ExtensionVersion = ""
	defer resetExtensionVersion()
	err := getExtensionAndRun([]string{"vm-application-manager", "enable"})
	require.Error(t, err)
}

func Test_failToCreateExtension(t *testing.T) {
	setupTest(t)
	// This will fail automatically because Guest Agent hasn't set the required sequence numbers
	err := getExtensionAndRun([]string{"vm-application-manager", "enable"})
	require.Error(t, err)
}

func Test_getVMPackageData_noSettings(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)
	err := customEnable(ext, noopHostGaCommunicator, 0)
	require.Error(t, err)
}

func Test_getVMPackageData_cannotDeserialize(t *testing.T) {
	setupTest(t)
	vmPackages := "yabasnarfle {}"

	ext := createTestVMExtension(t, vmPackages)
	err := customEnable(ext, noopHostGaCommunicator, 0)
	require.Error(t, err)
}

func Test_getVMPackageData_noApplications(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}

	ext := createTestVMExtension(t, vmApplications)
	err := customEnable(ext, noopHostGaCommunicator, 0)
	require.NoError(t, err)
}

func Test_getVMPackageData_valid(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "iggy",
			Order:           &order,
		},
	}

	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}
	hostGaCommunicator.SetupVMAppInfo("iggy", "1.0.1", "install")
	err := customEnable(ext, &hostGaCommunicator, 0)
	require.NoError(t, err)
}

func Test_getVMAppProtectedSettings_valid(t *testing.T) {
	setupTest(t)
	order := 1
	actions := extdeserialization.ActionSetting{
		ActionName:   "logging",
		ActionScript: "echo %CustomAction_blobURL%",
		Timestamp:    "20210604T155300Z",
		Parameters: []extdeserialization.ActionParameter{
			{
				ParameterName:  "blobURL",
				ParameterValue: "myaccount.blob.core.windows.net",
			},
		},
		TickCount: 10193113,
	}
	appSettings := extdeserialization.VmAppSetting{
		ApplicationName: "iggy",
		Order:           &order,
		Actions:         []*extdeserialization.ActionSetting{&actions},
	}
	vmAppProtectedSettings := extdeserialization.VmAppProtectedSettings{&appSettings}
	testSettings := handlersettings.HandlerSettings{
		PublicSettings:    "{}",
		ProtectedSettings: "[{\"applicationName\": \"iggy\", \"order\": 1, \"actions\": [{\"name\": \"logging\",\"script\": \"echo %CustomAction_blobURL%\",\"timestamp\": \"20210604T155300Z\",\"parameters\": [{\"name\": \"blobURL\",\"value\": \"myaccount.blob.core.windows.net\"}],\"tickCount\": 10193113}]}]",
	}

	out, err := extdeserialization.GetVMAppProtectedSettings(&testSettings)
	require.NoError(t, err)

	require.EqualValues(t, vmAppProtectedSettings[0].ApplicationName, out[0].ApplicationName)
	require.EqualValues(t, *vmAppProtectedSettings[0].Order, *out[0].Order)
	require.EqualValues(t, *vmAppProtectedSettings[0].Actions[0], *out[0].Actions[0])
}

func Test_getVMAppProtectedSettings_valid_no_custom_actions(t *testing.T) {
	setupTest(t)
	order := 1

	appSettings := extdeserialization.VmAppSetting{
		ApplicationName: "iggy",
		Order:           &order,
	}
	vmAppProtectedSettings := extdeserialization.VmAppProtectedSettings{&appSettings}
	testSettings := handlersettings.HandlerSettings{
		PublicSettings:    "{}",
		ProtectedSettings: "[{\"applicationName\": \"iggy\", \"order\": 1, \"tickCount\": 10193113}]",
	}

	out, err := extdeserialization.GetVMAppProtectedSettings(&testSettings)
	require.NoError(t, err)

	require.EqualValues(t, vmAppProtectedSettings[0].ApplicationName, out[0].ApplicationName)
	require.EqualValues(t, *vmAppProtectedSettings[0].Order, *out[0].Order)
}

func Test_getVMPackageData_noVersion(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "iggy",
			Order:           &order,
		},
	}

	hostGaCommunicator := NoopHostGaCommunicator{}
	hostGaCommunicator.SetupVMAppInfo("iggy", "", "install")
	ext := createTestVMExtension(t, vmApplications)
	err := customEnable(ext, &hostGaCommunicator, 0)
	require.Error(t, err)
}

func Test_GetApplicationMetadataWithInvalidRebootBehavior_DefaultsToNone(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "rebootapp",
			Order:           &order,
		},
	}

	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}
	hostGaCommunicator.SetupVMAppInfo("rebootapp", "1.0.1", "install")
	hostGaCommunicator.MetadataToReturn.RebootBehavior = "invalid"

	requestedSequenceNumber := *ext.CurrentSequenceNumber + 1
	err := customEnable(ext, &hostGaCommunicator, requestedSequenceNumber)
	require.NoError(t, err)

	// Test that registry file is written
	pkr, err := packageregistry.New(ext.ExtensionLogger, ext.HandlerEnv, 1*time.Second)
	require.NoError(t, err)
	defer pkr.Close()
	currentpackages, err := pkr.GetExistingPackages()
	require.NoError(t, err)
	require.Len(t, currentpackages, 1)
	require.Equal(t, packageregistry.NoAction, currentpackages[vmApplications[0].ApplicationName].OngoingOperation)
	require.Equal(t, packageregistry.None, currentpackages[vmApplications[0].ApplicationName].RebootBehavior)
	require.Contains(t, currentpackages[vmApplications[0].ApplicationName].Result, actionplan.Success)
}

func Test_getVMPackageDataCustomAction_valid(t *testing.T) {
	setupTest(t)
	order := 1
	actions := extdeserialization.ActionSetting{
		ActionName:   "Action1",
		ActionScript: "echo hello",
		Timestamp:    "20210604T155300Z",
		Parameters:   []extdeserialization.ActionParameter{},
		TickCount:    12346578,
	}
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "appNew",
			Order:           &order,
			Actions:         []*extdeserialization.ActionSetting{&actions},
		},
	}

	requestedSequenceNumber := uint(5)

	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}
	hostGaCommunicator.SetupVMAppInfo("appNew", "1.0.1", "install")
	hostGaCommunicator.MetadataToReturn.ConfigExists = true
	hostGaCommunicator.MetadataToReturn.PackageFileName = "package.exe"
	hostGaCommunicator.MetadataToReturn.ConfigFileName = "config.ini"

	err := customEnable(ext, &hostGaCommunicator, requestedSequenceNumber)
	require.NoError(t, err)
	// test that registry file is written
	pkr, err := packageregistry.New(ext.ExtensionLogger, ext.HandlerEnv, 1*time.Second)
	require.NoError(t, err)
	defer pkr.Close()
	currentpackages, err := pkr.GetExistingPackages()
	require.NoError(t, err)
	require.Len(t, currentpackages, 1)
	require.Equal(t, packageregistry.NoAction, currentpackages[vmApplications[0].ApplicationName].OngoingOperation)
	require.Contains(t, currentpackages[vmApplications[0].ApplicationName].Result, actionplan.Success)
	// test contents of the status file
	statusFilePath := filepath.Join(ext.HandlerEnv.StatusFolder, fmt.Sprintf("%d.status", requestedSequenceNumber))
	fileBytes, err := os.ReadFile(statusFilePath)
	require.NoError(t, err)
	statusReport := status.StatusReport{}
	err = json.Unmarshal(fileBytes, &statusReport)
	require.NoError(t, err)
	require.Equal(t, vmextension.EnableOperation.ToStatusName(), statusReport[0].Status.Operation)
	statusMessage := StatusMessage1{}
	smBytes := []byte(strings.SplitAfter(statusReport[0].Status.FormattedMessage.Message, "succeeded: ")[1])
	err = json.Unmarshal(smBytes, &statusMessage)
	require.NoError(t, err)
	require.Equal(t, vmApplications[0].ApplicationName, statusMessage.CurrentState[0].ApplicationName)
	require.Equal(t, currentSequenceNumber, requestedSequenceNumber)

	// Checking whether the custom action is recorded correctly in the status message
	// The number of actions run depends on whether we run the test individually (2) or with all package tests (3)
	require.Equal(t, actions.ActionName, statusMessage.ActionsPerformed[len(statusMessage.ActionsPerformed)-1].Operation)
	require.Equal(t, "SUCCESS", statusMessage.ActionsPerformed[len(statusMessage.ActionsPerformed)-1].Result)

	// test that the package file and config file name are being used
	require.Contains(t, hostGaCommunicator.PackageFileNameUsed, "package.exe")
	require.Contains(t, hostGaCommunicator.ConfigFileNameUsed, "config.ini")
}

// Test_customEnable_RetryAction_ReportsInInstanceViewStatus verifies that a retry
// custom action's outcome flows through the exact same status-file pipeline used for
// lifecycle operations (install/update/remove), not a separate reporting path, so it
// is visible in VM instance view.
func Test_customEnable_RetryAction_ReportsInInstanceViewStatus(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{ApplicationName: "appRetry", Order: &order},
	}
	requestedSequenceNumber := uint(1)

	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}
	hostGaCommunicator.SetupVMAppInfo("appRetry", "1.0.0", "install")

	// first enable: a normal install, no retry involved.
	require.NoError(t, customEnable(ext, &hostGaCommunicator, requestedSequenceNumber))

	// second enable: a retry action for the already-installed application.
	requestedSequenceNumber2 := uint(2)
	vmApplicationsWithRetry := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "appRetry",
			Order:           &order,
			Actions: []*extdeserialization.ActionSetting{
				{
					ActionName: packageregistry.RetryActionName,
					Timestamp:  "20240101T000000Z",
					TickCount:  999,
					Parameters: []extdeserialization.ActionParameter{
						{ParameterName: packageregistry.RetryRemovalPolicyParameterName, ParameterValue: "none"},
					},
				},
			},
		},
	}
	ext2 := createTestVMExtension(t, vmApplicationsWithRetry)
	ext2.CurrentSequenceNumber = &currentSequenceNumber
	require.NoError(t, customEnable(ext2, &hostGaCommunicator, requestedSequenceNumber2))

	statusFilePath := filepath.Join(ext2.HandlerEnv.StatusFolder, fmt.Sprintf("%d.status", requestedSequenceNumber2))
	fileBytes, err := os.ReadFile(statusFilePath)
	require.NoError(t, err)
	statusReport := status.StatusReport{}
	require.NoError(t, json.Unmarshal(fileBytes, &statusReport))
	require.Equal(t, string(status.StatusSuccess), string(statusReport[0].Status.Status))

	statusMessage := StatusMessage1{}
	smBytes := []byte(strings.SplitAfter(statusReport[0].Status.FormattedMessage.Message, "succeeded: ")[1])
	require.NoError(t, json.Unmarshal(smBytes, &statusMessage))

	var retryResult *actionplan.PackageOperationResult
	for i := range statusMessage.ActionsPerformed {
		if statusMessage.ActionsPerformed[i].Operation == packageregistry.RetryActionName {
			retryResult = &statusMessage.ActionsPerformed[i]
		}
	}
	require.NotNil(t, retryResult, "the retry outcome must be reported in instance-view status, same as lifecycle operations")
	require.Equal(t, "appRetry", retryResult.PackageName)
	require.Equal(t, actionplan.Success, retryResult.Result)

	require.Len(t, statusMessage.CurrentState, 1)
	require.Equal(t, "appRetry", statusMessage.CurrentState[0].ApplicationName)
}

// A retry targeting an application that was never actually installed must be skipped
// (not treated as a normal first install), reported in ActionsPerformed, and must not
// appear as a fake installed application in CurrentState.
func Test_customEnable_RetryAction_MissingApplicationIsSkippedAndReported(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "neverInstalled",
			Order:           &order,
			Actions: []*extdeserialization.ActionSetting{
				{
					ActionName: packageregistry.RetryActionName,
					Timestamp:  "20240101T000000Z",
					TickCount:  1,
					Parameters: []extdeserialization.ActionParameter{
						{ParameterName: packageregistry.RetryRemovalPolicyParameterName, ParameterValue: "none"},
					},
				},
			},
		},
	}
	requestedSequenceNumber := uint(1)

	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}
	// The application resolves fine against HostGA (it is part of the desired VM
	// application profile), but this is the very first enable: it has never actually
	// been installed, so a retry targeting it must be skipped rather than treated as
	// a normal first install.
	hostGaCommunicator.SetupVMAppInfo("neverInstalled", "1.0.0", "install")

	require.NoError(t, customEnable(ext, &hostGaCommunicator, requestedSequenceNumber))

	statusFilePath := filepath.Join(ext.HandlerEnv.StatusFolder, fmt.Sprintf("%d.status", requestedSequenceNumber))
	fileBytes, err := os.ReadFile(statusFilePath)
	require.NoError(t, err)
	statusReport := status.StatusReport{}
	require.NoError(t, json.Unmarshal(fileBytes, &statusReport))

	statusMessage := StatusMessage1{}
	smBytes := []byte(strings.SplitAfter(statusReport[0].Status.FormattedMessage.Message, "succeeded: ")[1])
	require.NoError(t, json.Unmarshal(smBytes, &statusMessage))

	var retryResult *actionplan.PackageOperationResult
	for i := range statusMessage.ActionsPerformed {
		if statusMessage.ActionsPerformed[i].Operation == packageregistry.RetryActionName {
			retryResult = &statusMessage.ActionsPerformed[i]
		}
	}
	require.NotNil(t, retryResult, "a skipped retry must still be reported in instance-view status")
	require.Contains(t, retryResult.Result, "Skipped")

	require.Empty(t, statusMessage.CurrentState, "a never-installed application must not appear as installed")

	pkr, err := packageregistry.New(ext.ExtensionLogger, ext.HandlerEnv, 1*time.Second)
	require.NoError(t, err)
	defer pkr.Close()
	currentpackages, err := pkr.GetExistingPackages()
	require.NoError(t, err)
	placeholder, exists := currentpackages["neverInstalled"]
	require.True(t, exists, "a placeholder must persist the consumed retry tick")
	require.True(t, placeholder.RetryPlaceholder)
}

func Test_getVMPackageDataCustomAction_CriticalError(t *testing.T) {
	setupTest(t)
	order := 1
	actions := extdeserialization.ActionSetting{
		ActionName:   "Action1",
		ActionScript: "echo hello",
		Timestamp:    "20210604T155300Z",
		Parameters:   []extdeserialization.ActionParameter{},
		TickCount:    12346578,
	}
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "",
			Order:           &order,
			Actions:         []*extdeserialization.ActionSetting{&actions},
		},
	}

	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}
	hostGaCommunicator.SetupVMAppInfo("iggy", "1.0.1", "install")
	err := customEnable(ext, &hostGaCommunicator, 0)
	require.Error(t, err)
}

func Test_getVMPackageData_noApplicationName(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "",
			Order:           &order,
		},
	}

	hostGaCommunicator := NoopHostGaCommunicator{}
	hostGaCommunicator.SetupVMAppInfo("iggy", "1.0.1", "install")
	ext := createTestVMExtension(t, vmApplications)
	err := customEnable(ext, &hostGaCommunicator, 0)
	require.Error(t, err)
}

func Test_main_statusIsWrittenForCriticalErrors(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "",
			Order:           &order,
		},
	}

	requestedSequenceNumber := uint(5)
	oldGetVMExtFunc := getExtensionInstanceFunc
	var ext *vmextension.VMExtension
	getExtensionInstanceFunc = func() (*vmextension.VMExtension, error) {
		ext = createTestVMExtension(t, vmApplications)
		ext.GetRequestedSequenceNumber = func() (uint, error) { return requestedSequenceNumber, nil }
		return ext, nil
	}
	defer func() {
		getExtensionInstanceFunc = oldGetVMExtFunc
	}()

	err := getExtensionAndRun([]string{"vm-application-manager", vmextension.EnableOperation.ToString()})
	require.NoError(t, err)
	statusFilePath := filepath.Join(ext.HandlerEnv.StatusFolder, fmt.Sprintf("%d.status", requestedSequenceNumber))
	fileBytes, err := os.ReadFile(statusFilePath)
	require.NoError(t, err)
	fileString := string(fileBytes)
	require.Contains(t, fileString, vmextension.EnableOperation.ToStatusName())
	require.Contains(t, fileString, status.StatusError)
	// test that the sequence number isn't updated
	// extension will retry the sequence number is the action plan could not be executed
	require.NotEqual(t, requestedSequenceNumber, currentSequenceNumber)

}

func Test_main_statusIsNotWrittenForFileLockErrors(t *testing.T) {
	setupTest(t)
	order := 1
	vmApplications := []extdeserialization.VmAppSetting{
		{
			ApplicationName: "",
			Order:           &order,
		},
	}

	requestedSequenceNumber := uint(6)
	oldGetVMExtFunc := getExtensionInstanceFunc
	var ext *vmextension.VMExtension
	getExtensionInstanceFunc = func() (*vmextension.VMExtension, error) {
		ext = createTestVMExtension(t, vmApplications)
		ext.GetRequestedSequenceNumber = func() (uint, error) { return requestedSequenceNumber, nil }
		return ext, nil
	}
	defer func() {
		getExtensionInstanceFunc = oldGetVMExtFunc
	}()

	oldCustomEnable := customEnableFunc
	customEnableFunc = func(ext *vmextension.VMExtension, hostgaCommunicator hostgacommunicator.IHostGaCommunicator, requestedSequenceNumber uint) error {
		return &lockedfile.FileLockTimeoutError{}
	}
	defer func() { customEnableFunc = oldCustomEnable }()

	err := getExtensionAndRun([]string{"vm-application-manager", vmextension.EnableOperation.ToString()})
	require.NoError(t, err)
	statusFilePath := filepath.Join(ext.HandlerEnv.StatusFolder, fmt.Sprintf("%d.status", requestedSequenceNumber))
	require.NoFileExists(t, statusFilePath)
}

func Test_main_nothingToProcess_noStatusUpdate(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}
	ext := createTestVMExtension(t, vmApplications)

	hostGaCommunicator := NoopHostGaCommunicator{}
	requestedSequenceNumber := uint(0)
	err := utils.ReportStatus(ext.HandlerEnv, requestedSequenceNumber, status.StatusError, vmextension.EnableOperation.ToStatusName(), "test")
	require.NoError(t, err)
	err = customEnable(ext, &hostGaCommunicator, requestedSequenceNumber)
	require.NoError(t, err)
	// ensure stautus file is not overwritten
	statusObj, err := utils.GetStatus(ext.HandlerEnv, requestedSequenceNumber)
	require.NoError(t, err)
	require.NotNil(t, statusObj)
	require.Equal(t, status.StatusError, statusObj.Status)
	require.Equal(t, requestedSequenceNumber, currentSequenceNumber)
}

func Test_main_transitioningStatusIsUpdated(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}
	ext := createTestVMExtension(t, vmApplications)

	hostGaCommunicator := NoopHostGaCommunicator{}
	requestedSequenceNumber := uint(0)
	err := utils.ReportStatus(ext.HandlerEnv, requestedSequenceNumber, status.StatusTransitioning, vmextension.EnableOperation.ToStatusName(), "test")
	require.NoError(t, err)
	err = customEnable(ext, &hostGaCommunicator, requestedSequenceNumber)
	require.NoError(t, err)
	// ensure error stautus file is not overwritten
	statusObj, err := utils.GetStatus(ext.HandlerEnv, requestedSequenceNumber)
	require.NoError(t, err)
	require.NotNil(t, statusObj)
	require.Equal(t, status.StatusSuccess, statusObj.Status)
	require.Equal(t, requestedSequenceNumber, currentSequenceNumber)
}

func Test_main_nothingToProcess_withStatus(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}
	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}
	requestedSequenceNumber := *ext.CurrentSequenceNumber + 1
	err := customEnable(ext, &hostGaCommunicator, requestedSequenceNumber)
	require.NoError(t, err)
	statusFilePath := filepath.Join(ext.HandlerEnv.StatusFolder, fmt.Sprintf("%d.status", requestedSequenceNumber))
	fileBytes, err := os.ReadFile(statusFilePath)
	require.NoError(t, err)
	fileString := string(fileBytes)
	require.Contains(t, fileString, vmextension.EnableOperation.ToStatusName())
	require.Contains(t, fileString, status.StatusSuccess)
	require.Equal(t, requestedSequenceNumber, currentSequenceNumber)
}

func Test_uninstall_cannotCreatePackageRegistry(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}
	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}

	// Set the config folder to an invalid path so we can't create a package registry
	ext.HandlerEnv.ConfigFolder = "/yabaflarg/flarpaglarp"

	err := doVmAppUninstallCallback(ext, &hostGaCommunicator)
	require.Error(t, err)
	require.EqualError(t, err, cannotCreatePackageRegistryError)
}

func Test_uninstall_cannotReadPackageRegistry(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}
	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}

	// Write an invalid registry so we can't create a package registry
	appRegistryFilePath := path.Join(ext.HandlerEnv.ConfigFolder, packageregistry.LocalApplicationRegistryFileName)
	os.WriteFile(appRegistryFilePath, []byte("}"), 0644)
	defer os.Remove(appRegistryFilePath)

	err := doVmAppUninstallCallback(ext, &hostGaCommunicator)
	require.Error(t, err)
	require.EqualError(t, err, "Could not read current package registry: invalid character '}' looking for beginning of value")
}

func Test_uninstall_noAppsToUninstall(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}
	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}

	package1 := path.Join(ext.HandlerEnv.ConfigFolder, "package1")
	package2 := path.Join(ext.HandlerEnv.ConfigFolder, "package2")
	package1Quotes := fmt.Sprintf("\"%v\"", package1)
	package2Quotes := fmt.Sprintf("\"%v\"", package2)

	// Create a package registry where the remove commands will write their respective files
	reg := packageregistry.CurrentPackageRegistry{"package1": &packageregistry.VMAppPackageCurrent{
		ApplicationName:    "package1",
		DirectDownloadOnly: false,
		InstallCommand:     "dontcare",
		RemoveCommand:      "echo moein > " + package1Quotes,
		UpdateCommand:      "dontcare",
		Version:            "1.2.3.1",
	}, "package2": &packageregistry.VMAppPackageCurrent{
		ApplicationName:    "package2",
		DirectDownloadOnly: true,
		InstallCommand:     "dontcare",
		RemoveCommand:      "echo moein > " + package2Quotes,
		UpdateCommand:      "dontcare",
		Version:            "1.2.3.2",
	}}

	pkgHndlr, err := packageregistry.New(nopLog(), ext.HandlerEnv, time.Second)
	assert.NoError(t, err, "operation should not throw error")
	err = pkgHndlr.WriteToDisk(reg)
	assert.NoError(t, err, "Should be able to write package registry to disk")
	pkgHndlr.Close()

	err = doVmAppUninstallCallback(ext, &hostGaCommunicator)
	require.NoError(t, err)

	// Verify we removed both apps, which deleted the files
	require.True(t, fileExists(package1), "First application was not removed")
	require.True(t, fileExists(package2), "Second application was not removed")
}

func Test_uninstall_uninstallApps(t *testing.T) {
	setupTest(t)
	vmApplications := []extdeserialization.VmAppSetting{}
	ext := createTestVMExtension(t, vmApplications)
	hostGaCommunicator := NoopHostGaCommunicator{}

	err := doVmAppUninstallCallback(ext, &hostGaCommunicator)
	require.NoError(t, err)
}

func fileExists(filePath string) bool {
	if _, err := os.Stat(filePath); errors.Is(err, os.ErrNotExist) {
		return false
	}

	return true
}

func resetExtensionVersion() {
	ExtensionVersion = "1.0.0"
}

func createSettings(settings interface{}) *handlersettings.HandlerSettings {
	if settings == nil {
		return &handlersettings.HandlerSettings{
			PublicSettings:    "",
			ProtectedSettings: "",
		}
	} else {
		b, _ := json.Marshal(settings)

		return &handlersettings.HandlerSettings{
			PublicSettings:    "",
			ProtectedSettings: string(b),
		}
	}
}

var one uint = 1

func createTestVMExtension(t *testing.T, settings interface{}) *vmextension.VMExtension {
	hs := createSettings(settings)

	configFolder := path.Join(maintestdir, "config")
	err := os.MkdirAll(configFolder, constants.FilePermissions_UserOnly_ReadWriteExecute)
	require.NoError(t, err)

	el := logging.New(nil)
	he := &handlerenv.HandlerEnvironment{
		HeartbeatFile: path.Join(maintestdir, "heartbeat.txt"),
		StatusFolder:  path.Join(maintestdir, "status"),
		ConfigFolder:  configFolder,
		LogFolder:     path.Join(maintestdir, "log"),
		DataFolder:    path.Join(maintestdir, "data"),
	}
	err = os.MkdirAll(he.StatusFolder, constants.FilePermissions_UserOnly_ReadWriteExecute)
	require.NoError(t, err)

	eem := extensionevents.New(el, he)
	currentSequenceNumber = 0
	return &vmextension.VMExtension{
		Name:                       ExtensionVersion,
		Version:                    ExtensionVersion,
		GetRequestedSequenceNumber: func() (uint, error) { return 2, nil },
		CurrentSequenceNumber:      &currentSequenceNumber,
		HandlerEnv:                 he,
		GetSettings: func() (*handlersettings.HandlerSettings, error) {
			return hs, nil
		},
		ExtensionLogger: el,
		ExtensionEvents: eem,
	}
}

// Test computeStatus when vmAppResults has items and no deployment failure
func Test_computeStatus_WithVMAppResults_Success(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	vmAppResults := actionplan.PackageOperationResults{
		actionplan.PackageOperationResult{
			PackageName: "testApp",
			AppVersion:  "1.0.0",
			Operation:   "install",
			Result:      "0",
		},
	}
	executeError := &actionplan.ExecuteError{}
	currentPkgReg := packageregistry.CurrentPackageRegistry{}

	updated, statusType, _ := computeStatus(ext, 1, &currentPkgReg, executeError, &vmAppResults, &vmAppResults)

	assert.True(t, updated)
	assert.Equal(t, status.StatusSuccess, statusType)
}

// Test computeStatus when no vmAppResults and status file doesn't exist
func Test_computeStatus_NoVMAppResults_NoStatusFile(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	executeError := &actionplan.ExecuteError{}
	currentPkgReg := packageregistry.CurrentPackageRegistry{}
	emptyResults := actionplan.PackageOperationResults{}

	updated, statusType, _ := computeStatus(ext, 1, &currentPkgReg, executeError, &emptyResults, nil)

	assert.True(t, updated)
	assert.Equal(t, status.StatusSuccess, statusType)
}

func Test_customEnable_HistoricalFailurePreservesNoOpRecovery(t *testing.T) {
	for _, tt := range []struct {
		name          string
		status        status.StatusType
		operation     string
		corrupt       bool
		hostGA        bool
		stable        status.StatusType
		want          status.StatusType
		retainMessage bool
	}{
		{name: "missing", want: status.StatusSuccess},
		{name: "corrupted", corrupt: true, want: status.StatusSuccess},
		{name: "transitioning", status: status.StatusTransitioning, operation: "Enable", want: status.StatusSuccess},
		{name: "disabled", status: status.StatusError, operation: "Disable", want: status.StatusSuccess},
		{name: "stable success", status: status.StatusSuccess, operation: "Enable", want: status.StatusSuccess, retainMessage: true},
		{name: "stable error", status: status.StatusError, operation: "Enable", want: status.StatusError, retainMessage: true},
		{name: "metadata error without backup", status: status.StatusError, operation: "Enable", hostGA: true, want: status.StatusSuccess},
		{name: "metadata error with success backup", status: status.StatusError, operation: "Enable", hostGA: true, stable: status.StatusSuccess, want: status.StatusSuccess, retainMessage: true},
		{name: "metadata error with error backup", status: status.StatusError, operation: "Enable", hostGA: true, stable: status.StatusError, want: status.StatusError, retainMessage: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupTest(t)
			settings := []extdeserialization.VmAppSetting{{
				ApplicationName:                 "app1",
				Version:                         "2.0.0",
				TreatFailureAsDeploymentFailure: true,
			}}
			ext := createTestVMExtension(t, settings)
			require.NoError(t, utils.ReportStatus(ext.HandlerEnv, 1, status.StatusError, "Enable", "previous sequence failed"))
			if tt.stable != "" {
				require.NoError(t, utils.ReportStatus(ext.HandlerEnv, 2, tt.stable, "Enable", "stored status"))
				require.NoError(t, utils.BackupStatusFile(ext.HandlerEnv.StatusFolder, 2))
			}
			if tt.corrupt {
				require.NoError(t, os.WriteFile(path.Join(ext.HandlerEnv.StatusFolder, "2.status"), []byte("{"), 0600))
			} else if tt.status != "" {
				message := "stored status"
				if tt.hostGA {
					message = hostgacommunicator.HostGaMetadataErrorPrefix + " transient"
				}
				require.NoError(t, utils.ReportStatus(ext.HandlerEnv, 2, tt.status, tt.operation, message))
			}
			current := &packageregistry.VMAppPackageCurrent{
				ApplicationName:  "app1",
				Version:          "2.0.0",
				OngoingOperation: packageregistry.Failed,
				Result:           "Update FAILED forced failure",
			}
			registry := packageregistry.CurrentPackageRegistry{"app1": current}
			handler, err := packageregistry.New(ext.ExtensionLogger, ext.HandlerEnv, time.Second)
			require.NoError(t, err)
			writeErr := handler.WriteToDisk(registry)
			closeErr := handler.Close()
			require.NoError(t, writeErr)
			require.NoError(t, closeErr)

			communicator := &NoopHostGaCommunicator{}
			communicator.SetupVMAppInfo("app1", "2.0.0", "")
			require.NoError(t, customEnable(ext, communicator, 2))

			saved, err := utils.GetStatus(ext.HandlerEnv, 2)
			require.NoError(t, err)
			assert.Equal(t, tt.want, saved.Status)
			if tt.retainMessage {
				assert.Contains(t, saved.FormattedMessage.Message, "stored status")
			}
			assert.Empty(t, communicator.PackageFileNameUsed, "historical failure must not trigger a new operation")
		})
	}
}

func Test_computeStatus_CurrentDeploymentFailure(t *testing.T) {
	for _, failDeployment := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure policy %t", failDeployment), func(t *testing.T) {
			setupTest(t)
			ext := createTestVMExtension(t, nil)
			require.NoError(t, utils.ReportStatus(ext.HandlerEnv, 2, status.StatusTransitioning, "Enable", "pending"))
			incoming := packageregistry.VMAppPackageIncomingCollection{{
				ApplicationName:                 "app1",
				Version:                         "2.0.0",
				InstallCommand:                  "fail-cmd",
				TreatFailureAsDeploymentFailure: failDeployment,
			}}
			plan := actionplan.New(packageregistry.CurrentPackageRegistry{}, incoming, ext.HandlerEnv, noopHostGaCommunicator, ext.ExtensionLogger, nil)
			registry := &mockInMemoryPackageRegistry{registry: packageregistry.CurrentPackageRegistry{}}
			executeError, result := plan.Execute(registry, ext.ExtensionEvents, &failingCommandHandler{})
			operations, ok := result.(*actionplan.PackageOperationResults)
			require.True(t, ok)
			require.Len(t, *operations, 1)

			updated, statusType, message := computeStatus(ext, 2, &registry.registry, executeError, operations, operations)

			assert.True(t, updated)
			expected := status.StatusSuccess
			if failDeployment {
				expected = status.StatusError
			}
			assert.Equal(t, expected, statusType)
			assert.Contains(t, message, "forced command failure")
		})
	}
}

// Test computeStatus when no vmAppResults and current status has HostGA error prefix but no last stable
func Test_computeStatus_NoVMAppResults_HostGAError_NoLastStable(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	// Write a status file with HostGA error prefix
	// ReportStatus adds "Enable failed: " prefix, but Contains still finds the HostGaMetadataErrorPrefix
	err := utils.ReportStatus(ext.HandlerEnv, 1, status.StatusError, "Enable", hostgacommunicator.HostGaMetadataErrorPrefix+" some error")
	require.NoError(t, err)

	seqNo := uint(1)
	ext.CurrentSequenceNumber = &seqNo

	executeError := &actionplan.ExecuteError{}
	currentPkgReg := packageregistry.CurrentPackageRegistry{}
	emptyResults := actionplan.PackageOperationResults{}

	updated, statusType, _ := computeStatus(ext, 1, &currentPkgReg, executeError, &emptyResults, nil)

	// HostGA error detected, no last stable status exists, so update to success
	assert.True(t, updated)
	assert.Equal(t, status.StatusSuccess, statusType)
}

// Test computeStatus when no vmAppResults and current status has HostGA error with last stable status
func Test_computeStatus_NoVMAppResults_HostGAError_WithLastStable(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	// First write a stable (lastgood) status file
	err := utils.ReportStatus(ext.HandlerEnv, 1, status.StatusSuccess, "Enable", "last good message")
	require.NoError(t, err)
	err = utils.BackupStatusFile(ext.HandlerEnv.StatusFolder, 1)
	require.NoError(t, err)

	// Now write a status file with HostGA error prefix
	// ReportStatus adds "Enable failed: " prefix, but Contains still finds the HostGaMetadataErrorPrefix
	err = utils.ReportStatus(ext.HandlerEnv, 1, status.StatusError, "Enable", hostgacommunicator.HostGaMetadataErrorPrefix+" some error")
	require.NoError(t, err)

	seqNo := uint(1)
	ext.CurrentSequenceNumber = &seqNo

	executeError := &actionplan.ExecuteError{}
	currentPkgReg := packageregistry.CurrentPackageRegistry{}
	emptyResults := actionplan.PackageOperationResults{}

	updated, statusType, msg := computeStatus(ext, 1, &currentPkgReg, executeError, &emptyResults, nil)

	// HostGA error detected, last stable status restored
	assert.True(t, updated)
	assert.Equal(t, status.StatusSuccess, statusType)
	assert.Contains(t, msg, "last good message")
}

// Test computeStatus when status is Transitioning and CurrentSequenceNumber is nil (first Enable)
func Test_computeStatus_StatusTransitioning_FirstEnable(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	// Write a transitioning status file
	err := utils.ReportStatus(ext.HandlerEnv, 1, status.StatusTransitioning, "Enable", "transitioning")
	require.NoError(t, err)

	// Set CurrentSequenceNumber to nil (first time Enable)
	ext.CurrentSequenceNumber = nil

	executeError := &actionplan.ExecuteError{}
	currentPkgReg := packageregistry.CurrentPackageRegistry{}
	emptyResults := actionplan.PackageOperationResults{}

	updated, statusType, _ := computeStatus(ext, 1, &currentPkgReg, executeError, &emptyResults, nil)

	assert.True(t, updated)
	assert.Equal(t, status.StatusSuccess, statusType)
}

func Test_computeStatus_NoVMAppResults_LastOperationDisable_UsesCurrentExecutionResult(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	err := utils.ReportStatus(ext.HandlerEnv, 1, status.StatusError, vmextension.DisableOperation.ToStatusName(), "disable completed")
	require.NoError(t, err)

	executeError := &actionplan.ExecuteError{}
	currentPkgReg := packageregistry.CurrentPackageRegistry{}
	emptyResults := actionplan.PackageOperationResults{}

	updated, statusType, _ := computeStatus(ext, 1, &currentPkgReg, executeError, &emptyResults, nil)

	assert.True(t, updated)
	assert.Equal(t, status.StatusSuccess, statusType)
}

type failingCommandHandler struct{}

func (f *failingCommandHandler) Execute(command string, workingDir, logDir string, waitForCompletion bool, el logging.ILogger) (int, error) {
	return 1, errors.New("forced command failure")
}

type mockInMemoryPackageRegistry struct {
	registry packageregistry.CurrentPackageRegistry
}

func (r *mockInMemoryPackageRegistry) GetExistingPackages() (packageregistry.CurrentPackageRegistry, error) {
	if r.registry == nil {
		r.registry = packageregistry.CurrentPackageRegistry{}
	}
	return r.registry, nil
}

func (r *mockInMemoryPackageRegistry) WriteToDisk(packageRegistry packageregistry.CurrentPackageRegistry) error {
	r.registry = packageRegistry
	return nil
}

func (r *mockInMemoryPackageRegistry) Close() error {
	return nil
}

func Test_computeStatus_NoVMAppResults_LastOperationDisable_DeploymentFailure_StatusError(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	err := utils.ReportStatus(ext.HandlerEnv, 1, status.StatusError, vmextension.DisableOperation.ToStatusName(), "disable completed")
	require.NoError(t, err)

	order := 1
	incoming := packageregistry.VMAppPackageIncomingCollection{
		&packageregistry.VMAppPackageIncoming{
			ApplicationName:                 "app1",
			Version:                         "1.0.0",
			InstallCommand:                  "fail-cmd",
			TreatFailureAsDeploymentFailure: true,
			Order:                           &order,
		},
	}

	actionPlan := actionplan.New(packageregistry.CurrentPackageRegistry{}, incoming, ext.HandlerEnv, noopHostGaCommunicator, ext.ExtensionLogger, nil)
	registry := &mockInMemoryPackageRegistry{registry: packageregistry.CurrentPackageRegistry{}}
	command := &failingCommandHandler{}
	executeError, _ := actionPlan.Execute(registry, ext.ExtensionEvents, command)

	emptyResults := actionplan.PackageOperationResults{}
	updated, statusType, _ := computeStatus(ext, 1, &registry.registry, executeError, &emptyResults, nil)

	assert.True(t, updated)
	assert.Equal(t, status.StatusError, statusType)
}

func Test_computeStatus_NoVMAppResults_LastOperationDisable_TakesPrecedenceOverHostGAFallback(t *testing.T) {
	setupTest(t)
	ext := createTestVMExtension(t, nil)

	err := utils.ReportStatus(ext.HandlerEnv, 1, status.StatusSuccess, vmextension.EnableOperation.ToStatusName(), "last good message")
	require.NoError(t, err)
	err = utils.BackupStatusFile(ext.HandlerEnv.StatusFolder, 1)
	require.NoError(t, err)

	// Disable is the last operation and message also contains HostGA prefix.
	// computeStatus should follow the Disable branch, not restore last stable status.
	err = utils.ReportStatus(ext.HandlerEnv, 1, status.StatusError, vmextension.DisableOperation.ToStatusName(), hostgacommunicator.HostGaMetadataErrorPrefix+" transient")
	require.NoError(t, err)

	executeError := &actionplan.ExecuteError{}
	currentPkgReg := packageregistry.CurrentPackageRegistry{}
	emptyResults := actionplan.PackageOperationResults{}

	updated, statusType, msg := computeStatus(ext, 1, &currentPkgReg, executeError, &emptyResults, nil)

	assert.True(t, updated)
	assert.Equal(t, status.StatusSuccess, statusType)
	assert.NotContains(t, msg, "last good message")
}
