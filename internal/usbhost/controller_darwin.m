// The controller, port, device and endpoint commands of a user-space USB host controller
// (IOUSBHost.framework's IOUSBHostControllerInterface), answered with Apple's state machines.
// Transfers are moved by Go (engine.go) through the mob_ep_* functions. Everything runs on the
// controller's serial queue. Needs com.apple.developer.usb.host-controller-interface.
#import <Foundation/Foundation.h>
#import <IOUSBHost/IOUSBHost.h>
#include <mach/mach_time.h>
#include <string.h>
#include "controller_darwin.h"
#include "_cgo_export.h"

static const NSUInteger kRootPort = 1;

static uint32_t msgType(const IOUSBHostCIMessage *m) {
	return (m->control & IOUSBHostCIMessageControlType) >> IOUSBHostCIMessageControlTypePhase;
}

static IOUSBHostCIDeviceSpeed speedOf(int usbip) {
	switch (usbip) {
	case 1: return IOUSBHostCIDeviceSpeedLow;
	case 3: return IOUSBHostCIDeviceSpeedHigh;
	case 5: return IOUSBHostCIDeviceSpeedSuper;
	case 6: return IOUSBHostCIDeviceSpeedSuperPlus;
	default: return IOUSBHostCIDeviceSpeedFull;
	}
}

@interface MobController : NSObject
@property(nonatomic) uintptr_t handle;
@property(nonatomic, strong) IOUSBHostControllerInterface *iface;
@property(nonatomic, strong) dispatch_queue_t queue;
@property(nonatomic, strong) dispatch_source_t frames;
@property(nonatomic, strong) NSMutableDictionary<NSNumber *, IOUSBHostCIDeviceStateMachine *> *devices;
@property(nonatomic, strong) NSMutableDictionary<NSNumber *, IOUSBHostCIEndpointStateMachine *> *endpoints;
@property(nonatomic) IOUSBHostCIDeviceSpeed speed;
@property(nonatomic) BOOL closing;
@end

@implementation MobController {
	mach_timebase_info_data_t _tb;
	uint64_t _epoch, _lastFrame;
	BOOL _haveFrame;
	BOOL _used[128];
}

- (instancetype)init {
	if ((self = [super init])) {
		mach_timebase_info(&_tb);
		_epoch = mach_absolute_time();
		_devices = [NSMutableDictionary new];
		_endpoints = [NSMutableDictionary new];
	}
	return self;
}

// nextFrame is a 1 ms USB frame number later than any reported before, and when it began: the
// kernel shuts the controller down when two reports carry the same frame.
- (uint64_t)nextFrame:(uint64_t *)timestamp {
	uint64_t ns = (mach_absolute_time() - _epoch) * _tb.numer / _tb.denom;
	uint64_t frame = ns / 1000000;
	if (_haveFrame && frame <= _lastFrame) frame = _lastFrame + 1;
	_lastFrame = frame;
	_haveFrame = YES;
	*timestamp = _epoch + frame * 1000000 * _tb.denom / _tb.numer;
	return frame;
}

- (NSUInteger)allocateAddress {
	for (NSUInteger a = 1; a < 128; a++) {
		if (!_used[a]) { _used[a] = YES; return a; }
	}
	return 0;
}

- (void)releaseAddress:(NSUInteger)a {
	if (a > 0 && a < 128) _used[a] = NO;
}

- (void)command:(const IOUSBHostCIMessage *)cmd {
	uint32_t type = msgType(cmd);
	NSError *err = nil;
	IOUSBHostCIMessageStatus ok = IOUSBHostCIMessageStatusSuccess, bad = IOUSBHostCIMessageStatusError;

	if (type >= IOUSBHostCIMessageTypeControllerPowerOn && type <= IOUSBHostCIMessageTypeControllerPause) {
		IOUSBHostCIControllerStateMachine *sm = self.iface.controllerStateMachine;
		BOOL fine = [sm inspectCommand:cmd error:&err];
		[sm respondToCommand:cmd status:fine ? ok : bad error:&err];
		return;
	}
	if (type == IOUSBHostCIMessageTypeControllerFrameNumber) {
		IOUSBHostCIControllerStateMachine *sm = self.iface.controllerStateMachine;
		BOOL fine = [sm inspectCommand:cmd error:&err];
		uint64_t ts = 0, frame = [self nextFrame:&ts];
		[sm respondToCommand:cmd status:fine ? ok : bad frame:frame timestamp:ts error:&err];
		return;
	}
	if (type >= IOUSBHostCIMessageTypePortPowerOn && type <= IOUSBHostCIMessageTypePortStatus) {
		IOUSBHostCIPortStateMachine *port = [self.iface getPortStateMachineForCommand:cmd error:&err];
		if (!port) return;
		BOOL fine = [port inspectCommand:cmd error:&err];
		if (fine) {
			switch (type) {
			case IOUSBHostCIMessageTypePortPowerOn: port.powered = YES; break;
			case IOUSBHostCIMessageTypePortPowerOff: port.powered = NO; break;
			case IOUSBHostCIMessageTypePortReset:
			case IOUSBHostCIMessageTypePortResume:
				fine = [port updateLinkState:IOUSBHostCILinkStateU0 speed:self.speed inhibitLinkStateChange:NO error:&err];
				break;
			case IOUSBHostCIMessageTypePortSuspend:
				fine = [port updateLinkState:IOUSBHostCILinkStateU3 speed:self.speed inhibitLinkStateChange:NO error:&err];
				break;
			default: break;
			}
		}
		[port respondToCommand:cmd status:fine ? ok : bad error:&err];
		// The device is plugged in as soon as the port has power.
		if (fine && type == IOUSBHostCIMessageTypePortPowerOn && !self.closing) port.connected = YES;
		return;
	}
	if (type == IOUSBHostCIMessageTypeDeviceCreate) {
		IOUSBHostCIDeviceStateMachine *sm = [[IOUSBHostCIDeviceStateMachine alloc] initWithInterface:self.iface command:cmd error:&err];
		if (!sm) {
			NSLog(@"mobd-usb: device create: %@", err);
			return;
		}
		NSUInteger addr = [self allocateAddress];
		if (addr == 0) {
			[sm respondToCommand:cmd status:IOUSBHostCIMessageStatusNoResources error:&err];
			return;
		}
		if (![sm respondToCommand:cmd status:ok deviceAddress:addr error:&err]) {
			[self releaseAddress:addr];
			return;
		}
		self.devices[@(addr)] = sm;
		if (!self.closing) mobCIDeviceCreated(self.handle, (uint8_t)addr, (char *)self.iface.uuid.UUIDString.UTF8String);
		return;
	}
	if (type >= IOUSBHostCIMessageTypeDeviceDestroy && type <= IOUSBHostCIMessageTypeDeviceUpdate) {
		NSUInteger addr = cmd->data0 & IOUSBHostCICommandMessageData0DeviceAddress;
		IOUSBHostCIDeviceStateMachine *sm = self.devices[@(addr)];
		if (!sm) return;
		BOOL fine = [sm inspectCommand:cmd error:&err];
		if (fine && !self.closing) {
			if (type == IOUSBHostCIMessageTypeDeviceDestroy) mobCIDeviceDestroyed(self.handle, (uint8_t)addr);
			if (type == IOUSBHostCIMessageTypeDevicePause) mobCIDevicePaused(self.handle, (uint8_t)addr);
		}
		[sm respondToCommand:cmd status:fine ? ok : bad error:&err];
		if (fine && type == IOUSBHostCIMessageTypeDeviceDestroy) {
			for (NSNumber *key in self.endpoints.allKeys) {
				if ((key.unsignedIntValue >> 8) == addr) [self.endpoints removeObjectForKey:key];
			}
			[self.devices removeObjectForKey:@(addr)];
			[self releaseAddress:addr];
		}
		return;
	}
	if (type == IOUSBHostCIMessageTypeEndpointCreate) {
		IOUSBHostCIEndpointStateMachine *sm = [[IOUSBHostCIEndpointStateMachine alloc] initWithInterface:self.iface command:cmd error:&err];
		if (!sm) {
			NSLog(@"mobd-usb: endpoint create: %@", err);
			return;
		}
		if (![sm respondToCommand:cmd status:ok error:&err]) return;
		uint16_t key = (uint16_t)(sm.deviceAddress << 8 | sm.endpointAddress);
		self.endpoints[@(key)] = sm;
		if (!self.closing) mobCIEndpointCreated(self.handle, key, (__bridge void *)sm);
		return;
	}
	if (type >= IOUSBHostCIMessageTypeEndpointDestroy && type <= IOUSBHostCIMessageTypeEndpointSetNextTransfer) {
		uint32_t dev = (cmd->data0 & IOUSBHostCICommandMessageData0DeviceAddress) >> IOUSBHostCICommandMessageData0DeviceAddressPhase;
		uint32_t ep = (cmd->data0 & IOUSBHostCICommandMessageData0EndpointAddress) >> IOUSBHostCICommandMessageData0EndpointAddressPhase;
		uint16_t key = (uint16_t)(dev << 8 | ep);
		IOUSBHostCIEndpointStateMachine *sm = self.endpoints[@(key)];
		if (!sm) return;
		BOOL fine = [sm inspectCommand:cmd error:&err];
		if (fine && !self.closing) {
			// Go stops using the ring before the response lets the kernel reuse it.
			switch (type) {
			case IOUSBHostCIMessageTypeEndpointDestroy: mobCIEndpointRemoved(self.handle, key); break;
			case IOUSBHostCIMessageTypeEndpointPause: mobCIEndpointPaused(self.handle, key); break;
			case IOUSBHostCIMessageTypeEndpointReset: mobCIEndpointReset(self.handle, key); break;
			default: break;
			}
		}
		[sm respondToCommand:cmd status:fine ? ok : bad error:&err];
		if (fine && type == IOUSBHostCIMessageTypeEndpointDestroy) [self.endpoints removeObjectForKey:@(key)];
		if (fine && type == IOUSBHostCIMessageTypeEndpointSetNextTransfer && !self.closing) mobCIDoorbell(self.handle, key);
		return;
	}
	NSLog(@"mobd-usb: ignoring command type 0x%x", type);
}

- (void)doorbells:(const IOUSBHostCIDoorbell *)bells count:(uint32_t)count {
	for (uint32_t i = 0; i < count; i++) {
		IOUSBHostCIDoorbell db = bells[i];
		uint32_t dev = (db & IOUSBHostCIDoorbellDeviceAddress) >> IOUSBHostCIDoorbellDeviceAddressPhase;
		uint32_t ep = (db & IOUSBHostCIDoorbellEndpointAddress) >> IOUSBHostCIDoorbellEndpointAddressPhase;
		uint16_t key = (uint16_t)(dev << 8 | ep);
		IOUSBHostCIEndpointStateMachine *sm = self.endpoints[@(key)];
		NSError *err = nil;
		if (!sm || ![sm processDoorbell:db error:&err]) continue;
		if (!self.closing) mobCIDoorbell(self.handle, key);
	}
}

- (void)updateFrame {
	IOUSBHostCIControllerStateMachine *sm = self.iface.controllerStateMachine;
	if (sm.controllerState != IOUSBHostCIControllerStateActive) return;
	uint64_t ts = 0, frame = [self nextFrame:&ts];
	NSError *err = nil;
	[sm enqueueUpdatedFrame:frame timestamp:ts error:&err];
}
@end

static NSData *capabilities(void) {
	IOUSBHostCIMessage msgs[2] = {
		{
			.control = (IOUSBHostCIMessageTypeControllerCapabilities << IOUSBHostCIMessageControlTypePhase) |
			           IOUSBHostCIMessageControlNoResponse | IOUSBHostCIMessageControlValid |
			           (1 << IOUSBHostCICapabilitiesMessageControlPortCountPhase),
			.data0 = (1 << IOUSBHostCICapabilitiesMessageData0CommandTimeoutThresholdPhase) | // 2 s
			         (2 << IOUSBHostCICapabilitiesMessageData0ConnectionLatencyPhase),          // 4 ms
			.data1 = 0,
		},
		{
			.control = (IOUSBHostCIMessageTypePortCapabilities << IOUSBHostCIMessageControlTypePhase) |
			           IOUSBHostCIMessageControlNoResponse | IOUSBHostCIMessageControlValid |
			           ((uint32_t)kRootPort << IOUSBHostCIPortCapabilitiesMessageControlPortNumberPhase),
			.data0 = (900 / 8) << IOUSBHostCIPortCapabilitiesMessageData0MaxPowerPhase,
			.data1 = 0,
		},
	};
	return [NSData dataWithBytes:msgs length:sizeof(msgs)];
}

void *mob_ci_new(uintptr_t handle, int usbip_speed, char *errbuf, int errlen) {
	@autoreleasepool {
		MobController *c = [MobController new];
		c.handle = handle;
		c.speed = speedOf(usbip_speed);
		c.queue = dispatch_queue_create("dev.mob.usb.controller", DISPATCH_QUEUE_SERIAL);
		__weak MobController *weak = c;
		NSError *err = nil;
		c.iface = [[IOUSBHostControllerInterface alloc] initWithCapabilities:capabilities()
		                                                              queue:c.queue
		                                                    interruptRateHz:0
		                                                              error:&err
		                                                     commandHandler:^(IOUSBHostControllerInterface *ci, IOUSBHostCIMessage cmd) {
			                                                     [weak command:&cmd];
		                                                     }
		                                                    doorbellHandler:^(IOUSBHostControllerInterface *ci, IOUSBHostCIDoorbell *bells, uint32_t count) {
			                                                    [weak doorbells:bells count:count];
		                                                    }
		                                                    interestHandler:NULL];
		if (!c.iface) {
			NSString *why = err ? err.localizedDescription : @"the USB host controller interface could not be created";
			if (errbuf && errlen > 0) strlcpy(errbuf, why.UTF8String, (size_t)errlen);
			return NULL;
		}
		c.frames = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, c.queue);
		dispatch_source_set_timer(c.frames, dispatch_time(DISPATCH_TIME_NOW, 100 * NSEC_PER_MSEC), 100 * NSEC_PER_MSEC, 10 * NSEC_PER_MSEC);
		dispatch_source_set_event_handler(c.frames, ^{ [weak updateFrame]; });
		dispatch_resume(c.frames);
		return (__bridge_retained void *)c;
	}
}

void mob_ci_post(void *ci, uintptr_t token) {
	MobController *c = (__bridge MobController *)ci;
	uintptr_t h = c.handle;
	dispatch_async(c.queue, ^{ mobCIRun(h, token); });
}

void mob_ci_destroy(void *ci) {
	@autoreleasepool {
		MobController *c = (__bridge_transfer MobController *)ci;
		dispatch_sync(c.queue, ^{
			c.closing = YES;
			mobCIClosing(c.handle);
			IOUSBHostCIPortStateMachine *port = [c.iface getPortStateMachineForPort:kRootPort error:nil];
			if (port.powered) port.connected = NO; // unplugged: macOS removes the device
		});
		[NSThread sleepForTimeInterval:0.3];
		dispatch_source_cancel(c.frames);
		[c.iface destroy];
		dispatch_sync(c.queue, ^{
			[c.endpoints removeAllObjects];
			[c.devices removeAllObjects];
		});
	}
}

static IOUSBHostCIEndpointStateMachine *ring(void *ep) { return (__bridge IOUSBHostCIEndpointStateMachine *)ep; }

int mob_ep_active(void *ep) {
	return ring(ep).endpointState == IOUSBHostCIEndpointStateActive;
}

int mob_ep_current(void *ep, uint32_t *control, uint32_t *data0, uint64_t *data1) {
	const IOUSBHostCIMessage *m = ring(ep).currentTransferMessage;
	if (!m || !(m->control & IOUSBHostCIMessageControlValid)) return 0;
	*control = m->control;
	*data0 = m->data0;
	*data1 = m->data1;
	return 1;
}

int mob_ep_read(void *ep, void *dst, int n) {
	const IOUSBHostCIMessage *m = ring(ep).currentTransferMessage;
	if (!m || msgType(m) != IOUSBHostCIMessageTypeNormalTransfer || n <= 0) return 0;
	uint32_t length = m->data0 & IOUSBHostCINormalTransferData0Length;
	if ((uint32_t)n > length) n = (int)length;
	memcpy(dst, (const void *)(uintptr_t)m->data1, (size_t)n);
	return n;
}

int mob_ep_complete(void *ep, int status, const void *src, int n, int actual) {
	IOUSBHostCIEndpointStateMachine *sm = ring(ep);
	const IOUSBHostCIMessage *m = sm.currentTransferMessage;
	if (!m) return 0;
	NSUInteger length = 0;
	if (msgType(m) == IOUSBHostCIMessageTypeNormalTransfer) {
		uint32_t room = m->data0 & IOUSBHostCINormalTransferData0Length;
		if (n > 0 && src) memcpy((void *)(uintptr_t)m->data1, src, MIN((uint32_t)n, room));
		length = MIN((uint32_t)(actual > 0 ? actual : 0), room);
	}
	NSError *err = nil;
	return [sm enqueueTransferCompletionForMessage:m status:(IOUSBHostCIMessageStatus)status transferLength:length error:&err] ? 1 : 0;
}
