package domain

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"time"
)

// ID is a stable opaque identifier (ULID-like: 48-bit ms time + 80-bit entropy).
type ID string

func NewID() ID {
	var b [16]byte
	ms := uint64(time.Now().UTC().UnixMilli())
	binary.BigEndian.PutUint64(b[0:8], ms<<16) // top 48 bits of time in first 6 bytes roughly
	// Overwrite cleanly: 6 bytes time, 10 bytes entropy.
	binary.BigEndian.PutUint16(b[0:2], uint16(ms>>32))
	binary.BigEndian.PutUint32(b[2:6], uint32(ms))
	if _, err := rand.Read(b[6:]); err != nil {
		panic(fmt.Sprintf("netwatch: entropy: %v", err))
	}
	return ID(fmt.Sprintf("%x", b[:]))
}

func (id ID) String() string { return string(id) }

func (id ID) IsZero() bool { return id == "" }

type (
	HostID        ID
	EndpointID    ID
	MonitorID     ID
	GroupID       ID
	ObservationID ID
	IncidentID    ID
)
