// Package v1alpha1 contains the GPUSimNode API types: the shared, versioned
// state of the simulated GPUs on one node. spec holds the desired faults
// (written by operators, e.g. via the gpu-sim CLI); status holds the observed
// device state (written only by the device plugin on that node).
package v1alpha1

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// API identity.
const (
	Group        = "simulator.itdrills.com"
	Version      = "v1alpha1"
	GroupVersion = Group + "/" + Version
	Kind         = "GPUSimNode"
	ListKind     = "GPUSimNodeList"
	Resource     = "gpusimnodes"
	// MaxFaults bounds spec.faults (also enforced by the CRD schema).
	MaxFaults = 64
)

// GVR is the GroupVersionResource of GPUSimNode.
var GVR = schema.GroupVersionResource{Group: Group, Version: Version, Resource: Resource}

// FaultType is a simulated fault applied to one device.
type FaultType string

// Supported fault types.
const (
	// FaultUnhealthy marks the device unhealthy (not allocatable).
	FaultUnhealthy FaultType = "Unhealthy"
	// FaultOverTemperature marks the device unhealthy and reports 95 °C.
	FaultOverTemperature FaultType = "OverTemperature"
	// FaultMemoryPressure keeps the device healthy and reports 95 % memory used.
	FaultMemoryPressure FaultType = "MemoryPressure"
)

// FaultTypes lists all supported fault types.
var FaultTypes = []FaultType{FaultUnhealthy, FaultOverTemperature, FaultMemoryPressure}

// LoadProfile names a simulated workload.
type LoadProfile string

// Supported load profiles.
const (
	// LoadTraining is almost full utilization with short checkpoint pauses.
	LoadTraining LoadProfile = "Training"
	// LoadInference is utilization in waves.
	LoadInference LoadProfile = "Inference"
	// LoadLeak fills the memory within a few minutes.
	LoadLeak LoadProfile = "Leak"
)

// Device health values.
const (
	HealthHealthy   = "Healthy"
	HealthUnhealthy = "Unhealthy"
)

// Plugin states reported in status.pluginState.
const (
	PluginStarting = "Starting"
	PluginServing  = "Serving"
	PluginOutage   = "Outage"
)

// Fault is one desired fault. (device, type) is unique within spec.faults.
type Fault struct {
	Device string    `json:"device"`
	Type   FaultType `json:"type"`
	Reason string    `json:"reason,omitempty"`
}

// Load assigns a simulated workload to one device. It takes effect only while
// a pod holds the device.
type Load struct {
	Device  string      `json:"device"`
	Profile LoadProfile `json:"profile"`
}

// GPUSimNodeSpec is the desired fault state of a simulation node.
type GPUSimNodeSpec struct {
	Faults []Fault `json:"faults,omitempty"`
	// PluginOutage makes the device plugin deregister from the kubelet until cleared.
	PluginOutage bool `json:"pluginOutage,omitempty"`
	// Loads is used only when the plugin runs with the load simulation enabled.
	Loads []Load `json:"loads,omitempty"`
}

// DeviceStatus is the observed state of one simulated device.
type DeviceStatus struct {
	ID                 string `json:"id"`
	UUID               string `json:"uuid"`
	Index              int    `json:"index"`
	Model              string `json:"model"`
	MemoryMiB          int64  `json:"memoryMiB"`
	MemoryUsedMiB      int64  `json:"memoryUsedMiB"`
	TemperatureC       int    `json:"temperatureC"`
	PowerDrawW         int    `json:"powerDrawW"`
	PowerLimitW        int    `json:"powerLimitW"`
	UtilizationPercent int    `json:"utilizationPercent"`
	// MemoryUtilPercent is the activity of the memory interface, not its fill level.
	MemoryUtilPercent int         `json:"memoryUtilPercent,omitempty"`
	ClockMHz          int         `json:"clockMHz,omitempty"`
	Health            string      `json:"health"`
	Faults            []FaultType `json:"faults,omitempty"`
	// Pod (namespace/name) and Load are set only by the load simulation.
	Pod  string      `json:"pod,omitempty"`
	Load LoadProfile `json:"load,omitempty"`
}

// GPUSimNodeStatus is the observed state, written only by the device plugin.
type GPUSimNodeStatus struct {
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	PluginState        string             `json:"pluginState,omitempty"`
	ResourceName       string             `json:"resourceName,omitempty"`
	Devices            []DeviceStatus     `json:"devices,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
	LastUpdateTime     metav1.Time        `json:"lastUpdateTime,omitempty"`
}

// GPUSimNode is the shared state object of one simulation node (name = node name).
type GPUSimNode struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              GPUSimNodeSpec   `json:"spec,omitempty"`
	Status            GPUSimNodeStatus `json:"status,omitempty"`
}

// FromUnstructured converts an unstructured object into a GPUSimNode.
func FromUnstructured(u *unstructured.Unstructured) (*GPUSimNode, error) {
	var n GPUSimNode
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.UnstructuredContent(), &n); err != nil {
		return nil, fmt.Errorf("decode %s: %w", Kind, err)
	}
	return &n, nil
}

// ToUnstructured converts the GPUSimNode into an unstructured object with
// apiVersion and kind set.
func (n *GPUSimNode) ToUnstructured() (*unstructured.Unstructured, error) {
	c := *n
	c.APIVersion, c.Kind = GroupVersion, Kind
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&c)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", Kind, err)
	}
	return &unstructured.Unstructured{Object: m}, nil
}
