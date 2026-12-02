// Command usbip-emul is a USB/IP server for mobd's emulated loopback device (1209:0001): a test
// exporter for importers outside mobd, such as usbip-win2's `usbip attach` on Windows
// (docs/windows-usb-importer.md, phase 0).
//
//	usbip-emul [-listen 127.0.0.1:3240] [-bus-id 1-1]
package main

import (
	"flag"
	"log"
	"net"

	"github.com/xrdavies/mobd/internal/usbip"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:3240", "Address to listen on")
	busID := flag.String("bus-id", "1-1", "Bus ID the device is exported as")
	flag.Parse()
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("serving the emulated device %04x:%04x as %s on %s", usbip.LoopbackVendor, usbip.LoopbackProduct, *busID, l.Addr())
	for {
		c, err := l.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func() {
			log.Printf("%s: connected", c.RemoteAddr())
			err := usbip.Serve(c, &usbip.Loopback{BusID: *busID})
			log.Printf("%s: closed (%v)", c.RemoteAddr(), err)
		}()
	}
}
