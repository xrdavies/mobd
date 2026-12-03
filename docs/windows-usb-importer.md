Status: phase 1 built 2026-12-02; a real Pixel 9a shared from Mob Desktop worked through it, adb
included, 2026-12-03. The importer attaches mobd's emulated device through the real
manager and usbip-win2, as an administrator and as a standard user (opt-in end-to-end test). A real
Test machine: a Windows 11 ARM64 VM in UTM on
the Mac Studio (no physical Windows machine).

Part of [USB redirection](usb-redirection.md), which stays the contract (API, sessions, tunnel,
authorization). This document only adds the Windows side of importing, after the
[macOS importer](macos-usb-importer.md).

This document has three parts: [the feature](#part-1-feature), [the decisions](#part-2-decisions)
and [the design](#part-3-design).

## Part 1: Feature

### Problem

A device shared from Mob Desktop appears on a Linux or Mac office computer as if plugged in. On a
Windows office computer, `GET /usb` says importing is not supported, and nothing happens. Windows
has no USB/IP in the box, and unlike macOS it gives no user-space way to present a USB device: that
takes a kernel driver for a virtual host controller (Microsoft's UDE).

### What the feature does

The same as on Linux and macOS: a shared device appears in Device Manager, its Windows driver loads,
and tools (flashers, OpenOCD, serial terminals on its COM port) and the agents there use it
unchanged. Stopping the share, a lost connection or revoking the laptop's pairing unplugs it.

### What the user does

Once, as administrator: install usbip-win2 (its signed installer). `mobd usb status` says
*ready*, or names what is missing with the download link; Mob Desktop shows the same. No other
setup: mobd runs as the user and drives usbip-win2's tool for each share.

### Out of scope

- Mob writing or signing its own Windows kernel driver.
- Sharing (exporting) from Windows: that is Mob Desktop's side, tracked in
  [USB redirection](usb-redirection.md).
- mobd's Windows service: the importer works under `mobd serve` and later under the service
  ([Windows](windows.md), stage 1).

## Part 2: Decisions

### D1. Kernel driver: usbip-win2, installed by the user

- **Options:** (a) our own UDE driver; (b) usbip-win2, bundled with mobd; (c) usbip-win2, installed
  by the user from its release.
- **Choice:** (c).
- **Reason:** (a) needs an EV certificate, Microsoft attestation signing and kernel work we cannot
  test well. usbip-win2 (BSD-2-Clause) is a maintained USB/IP client for Windows 10 1903+ x64 and
  Windows 11 ARM64 whose drivers are Microsoft-signed, so no test mode. Installing a driver needs
  administrator rights and restarts the USB 3.0 hubs, so it should be a step the user chooses, not
  a side effect of installing mobd; bundling (b) also ties our releases to theirs.

### D2. The driver connects to a one-time port on 127.0.0.1

- **Options:** (a) feed the driver a socket mobd already has; (b) a local TCP port the driver
  connects to.
- **Choice:** (b). For each share mobd listens on `127.0.0.1:0`, runs
  `usbip --tcp-port PORT attach --remote 127.0.0.1 --bus-id BUSID --once`, accepts exactly one
  connection and closes the listener.
- **Reason:** the driver opens its own connection from the kernel (Winsock Kernel) and has no way to
  take an existing socket. `--tcp-port` and `--once` exist in its CLI (no retries against a port
  that is gone).

### D3. mobd answers the driver's import itself

- **Options:** (a) relay the driver's `OP_REQ_IMPORT` through the tunnel; (b) mobd keeps doing the
  import on the tunnel, as on Linux and macOS, and answers the driver's import from the device it
  got.
- **Choice:** (b).
- **Reason:** the manager's flow (`internal/usb/manager.go`: import on the tunnel, check the bus ID,
  then `Attach`) stays the same on every system. The driver's request must name the same bus ID;
  anything else is refused and the connection closed.

### D4. A connection, not a file descriptor, on Windows

- **Choice:** on Windows the manager's two ends are a connected loopback TCP pair (`net.Conn`), not a
  Unix socket pair (the dialed end is checked to be the accepted one); an importer that implements
  `ConnAttacher` gets the importer end as a connection instead of `Attach(fd, …)`, and relays it to
  the driver's connection.
- **Reason:** Go cannot turn a Windows socket into an `*os.File`, and the driver cannot take one
  anyway (D2). The relay costs a copy per URB inside one process, small next to the network.

### D5. The local port only takes the one expected connection

The listener is on loopback, accepts one connection, and closes as soon as it has it or after a
short timeout. A program of the same user could race the driver for it; the first message must be
`OP_REQ_IMPORT` for the shared bus ID or mobd closes the connection and fails the share. Spike
question: whether the driver's connection can be told from others (it comes from the kernel, not a
user process).

### D6. Readiness says exactly what is missing

`mobd usb status` and `GET /usb` report backend `usbip-win2` and ready only when `usbip.exe` is
found (its install folder, else `PATH`) and its driver answers (`usbip port`). Otherwise the detail
names the fix with the download link, in backticks for Desktop to show as a command where there is
one.

## Part 3: Design

### Flow of one share

```mermaid
sequenceDiagram
    participant D as Mob Desktop
    participant M as mobd (Windows)
    participant U as usbip.exe
    participant K as usbip-win2 driver
    D->>M: tunnel (USB/IP)
    M->>D: OP_REQ_IMPORT busid
    D->>M: device
    M->>M: listen 127.0.0.1:P
    M->>U: --tcp-port P attach -r 127.0.0.1 -b busid --once
    U->>K: attach
    K->>M: connect, OP_REQ_IMPORT busid
    M->>K: device (from the tunnel's import)
    K-->>D: URBs, relayed by mobd
    U-->>M: hub port (terse)
```

Detach: `usbip detach --port N`, then the tunnel closes, as on the other systems.

### Pieces

| Piece | File |
| --- | --- |
| Manager: `stream` ends, `ConnAttacher` for importers that take the connection | `internal/usb/manager.go` |
| Loopback socket pair for the manager | `internal/usb/socketpair_windows.go` |
| Importer: readiness (cached 30 s), attach (listen, `usbip attach --once --terse`, answer the driver's import with `usbip.ServeOp`, relay), detach, local bus ID `usbip-N` from `usbip port` | `internal/usb/importer_windows.go` |
| Tests: output parsing, the pair, opt-in end-to-end (`MOBD_USB_E2E=1`) | `internal/usb/importer_windows_test.go` |
| `mobd usb status` on Windows; `setup` says to install usbip-win2 | `cmd/mobd/usb.go` (unchanged) |
| Test exporter for importers outside mobd | `cmd/usbip-emul` |

`usbip.exe` is found at `$MOBD_USBIP`, else `%ProgramFiles%\USBip\usbip.exe`, else `PATH`; it runs
without a console window. To run the Windows tests from a Mac: `GOOS=windows GOARCH=arm64 go test -c
./internal/usb`, copy the `.exe` and run it with `MOBD_USB_E2E=1` (in PowerShell, quote `"-test.v"`).

### Spike results (phase 0, 2026-12-02)

Windows 11 Pro ARM64 (build 26300) in UTM (QEMU, hypervisor) on the Mac Studio; usbip-win2
0.9.8.1 ARM64 (Authenticode valid, OSSign); mobd's emulated device served by `cmd/usbip-emul` on
`127.0.0.1:PORT`.

- **Installs and loads in the VM.** The silent installer (`/VERYSILENT /SUPPRESSMSGBOXES
  /NORESTART`) adds the drivers and asks for a restart; after it, Device Manager shows "USBip 3.X
  Emulated Host Controller", status OK. No test signing.
- **Our USB/IP stream works unchanged.** `usbip --tcp-port PORT list -r 127.0.0.1` lists the device;
  `attach -r 127.0.0.1 -b 1-1 --once --terse` prints the hub port (`1`); `usbip port` shows it at High
  Speed; Windows enumerates it as "Mob USB/IP loopback", `USB\VID_1209&PID_0001\0001` (status Error
  only because no driver matches a vendor-class device). `detach --all` removes it.
- **No administrator needed.** The same works as a standard user (`tester`, not elevated): list,
  attach, port, detach. So a per-user mobd can attach without a helper (D1 stands).
- **The driver's connection is an ordinary loopback TCP connection** from an ephemeral port; it
  cannot be told from a user program's by address, so D5's check of the first message stays.
- **Any user can detach any port** (`detach --all` as `tester` would remove another user's
  devices). mobd detaches only the port it attached; a multi-user Windows office computer shares
  one controller.

Real share, 2026-12-03: Mob Desktop 0.8.2 on the Mac Studio shared a Pixel 9a (ADB interface,
`adb kill-server` first) with `mobd serve` (this branch) in the VM over UTM's network. usbip-win2
put it on hub port 1 at High Speed; Device Manager showed "Pixel 9a", status OK, with the phone's
serial; mobd logged `02-1.1 attached as usbip-1`. Google's adb for Windows (x64, emulated) listed it,
the phone asked to trust the VM, then a 20 MB push/pull round trip matched (SHA-256) at 3.5 MB/s
out and 10.8 MB/s back. Found on the way: Windows adds "block" firewall rules for a new listening
program nobody approved (removed by hand; the installer will need a rule), and Mob Desktop needs
macOS's Local Network permission to open the tunnel to a local address ("No route to host" otherwise).

Still open:
- The device's location for `LocalBusID`: `usbip port` gives the hub port; mapping it to a Device
  Manager instance is to do.
- Behaviour when the tunnel drops mid-transfer.
- Test-VM notes: Windows Update restarted the VM mid-test (turned off there); the UTM network is
  Public by default, which blocks the OpenSSH rule.

### Phases

0. **Spike** in the VM: install usbip-win2; attach mobd's emulated device served from a small test
   program on a loopback port; then a real share from Mob Desktop (`MOB_USB_EMULATED=1`) to
   `mobd serve` in the VM.
1. **Importer** (`importer_windows.go`, loopback pair, import answer), tests, `mobd usb status`.
   Built 2026-12-02; the end-to-end test passes in the VM as `mob` and as `tester` (0.3 s).
2. **Real devices** through the VM's USB passthrough is not possible, so: the emulated device, then a
   real share from a Mac to the VM (a debug probe or the Pixel's adb interface).
3. **Site and Desktop text**, once released.
