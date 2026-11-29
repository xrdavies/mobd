package usbhost

import "encoding/binary"

// decode reads a transfer message (IOUSBHostCIMessage); it is kept apart from the macOS glue so
// it can be tested anywhere. Setup bytes are data1 in little-endian order (USB's own layout).
func decode(control, data0 uint32, data1 uint64) Message {
	const (
		typeSetup     = 0x38
		typeNormal    = 0x39
		typeStatus    = 0x3a
		typeIsoch     = 0x3b
		typeLink      = 0x3c
		ctlNoResponse = 1 << 14
		ctlValid      = 1 << 15
		lengthMask    = 1<<28 - 1
	)
	if control&ctlValid == 0 {
		return Message{}
	}
	m := Message{NeedsResponse: control&ctlNoResponse == 0, Length: int(data0 & lengthMask)}
	switch control & 0x3f {
	case typeSetup:
		m.Kind, m.Length = KindSetup, 0
		binary.LittleEndian.PutUint64(m.Setup[:], data1)
	case typeNormal:
		m.Kind = KindNormal
	case typeStatus:
		m.Kind, m.Length = KindStatus, 0
	case typeIsoch:
		m.Kind = KindIsochronous
	case typeLink:
		m.Kind, m.Length = KindLink, 0
	default:
		m.Kind = KindOther
	}
	return m
}
