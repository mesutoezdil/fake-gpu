//go:build !linux

package mockdriver

import (
	"errors"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

var errLinuxOnly = errors.New("the CUSE device backend needs Linux")

// Provider cannot be created on this platform.
type Provider struct{ Errors chan error }

func New(root, hostDev, helper string) (*Provider, error) { return nil, errLinuxOnly }

func (*Provider) Reconcile(*profile.Profile) error { return errLinuxOnly }
func (*Provider) RemoveDevice(int) error           { return errLinuxOnly }
func (*Provider) RestoreDevice(int) error          { return errLinuxOnly }
func (*Provider) Close()                           {}
