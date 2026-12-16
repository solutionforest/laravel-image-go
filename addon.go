package image

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Addon is a named post-transform plugin. Addons run after the standard transform, overlay and
// metadata stages and before encoding; they are selected via signed URL parameters
// `addon=<name>` and optional `addon_opt=<value>`. This lets optional capabilities (for example
// background removal via a sidecar/model) live outside the core package while sharing the signed
// URL contract, derivative cache, encoders and metrics.
type Addon interface {
	// Name is the addon identifier used in `addon=` ([A-Za-z0-9_.-]+, max 64 chars).
	Name() string
	// Apply transforms the processed image. options is the decoded addon_opt value, or "".
	Apply(ctx context.Context, img *Image, options string) (*Image, error)
}

var addonRegistry = struct {
	sync.RWMutex
	byName map[string]Addon
}{byName: map[string]Addon{}}

func validAddonName(name string) bool {
	return name != "" && len(name) <= 64 && validPresetName(name)
}

// RegisterAddon registers or replaces an addon by name.
func RegisterAddon(addon Addon) error {
	if addon == nil {
		return newInvalidParamError("addon must not be nil")
	}
	name := strings.TrimSpace(addon.Name())
	if !validAddonName(name) {
		return newInvalidParamError(fmt.Sprintf("addon name %q must match [A-Za-z0-9_.-] and be at most 64 characters", name))
	}
	addonRegistry.Lock()
	addonRegistry.byName[name] = addon
	addonRegistry.Unlock()
	return nil
}

// UnregisterAddon removes a registered addon and reports whether one was present.
func UnregisterAddon(name string) bool {
	addonRegistry.Lock()
	defer addonRegistry.Unlock()
	if _, ok := addonRegistry.byName[name]; !ok {
		return false
	}
	delete(addonRegistry.byName, name)
	return true
}

// RegisteredAddons returns the registered addon names in sorted order.
func RegisteredAddons() []string {
	addonRegistry.RLock()
	names := make([]string, 0, len(addonRegistry.byName))
	for name := range addonRegistry.byName {
		names = append(names, name)
	}
	addonRegistry.RUnlock()
	slices.Sort(names)
	return names
}

func lookupAddon(name string) (Addon, bool) {
	addonRegistry.RLock()
	defer addonRegistry.RUnlock()
	addon, ok := addonRegistry.byName[name]
	return addon, ok
}

func hasAddon(name string) bool {
	_, ok := lookupAddon(name)
	return ok
}

// ApplyAddon applies a registered addon by name to the image (fluent parity for `addon=`).
func (img *Image) ApplyAddon(ctx context.Context, name, options string) (*Image, error) {
	addon, ok := lookupAddon(name)
	if !ok {
		return nil, newInvalidParamError(fmt.Sprintf("unknown addon %q", name))
	}
	out, err := addon.Apply(ctx, img, options)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("image: addon returned a nil image")
	}
	return out, nil
}
