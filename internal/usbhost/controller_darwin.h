#pragma once
// A user-space USB host controller with one root port (IOUSBHostControllerInterface) presenting
// one imported device (controller_darwin.m). Go (controller_darwin.go) moves its transfers.
#include <stdint.h>

// mob_ci_new creates the controller; usbip_speed is the device's USB/IP speed. NULL on failure,
// with the reason in err (for instance a missing entitlement). handle is passed to the callbacks.
void *mob_ci_new(uintptr_t handle, int usbip_speed, char *err, int errlen);
// mob_ci_post runs mobCIRun(handle, token) on the controller's queue.
void mob_ci_post(void *ci, uintptr_t token);
// mob_ci_destroy disconnects the device, removes the controller and waits for its queue.
void mob_ci_destroy(void *ci);

// Endpoint rings, used on the controller's queue only.
int mob_ep_active(void *ep);
int mob_ep_current(void *ep, uint32_t *control, uint32_t *data0, uint64_t *data1);
int mob_ep_read(void *ep, void *dst, int n);
int mob_ep_complete(void *ep, int status, const void *src, int n, int actual);
