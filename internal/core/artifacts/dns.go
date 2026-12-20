package artifacts

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
)

// QType is a DNS query record type supported for custom-domain verification.
type QType uint8

const (
	// QTypeA queries IPv4 address records (type 1).
	QTypeA QType = iota + 1
	// QTypeAAAA queries IPv6 address records (type 28).
	QTypeAAAA
	// QTypeCNAME queries canonical name records (type 5).
	QTypeCNAME
	// QTypeTXT queries text records (type 16).
	QTypeTXT
)

// Code returns the wire RFC 1035 QTYPE integer code.
func (q QType) Code() uint16 {
	switch q {
	case QTypeA:
		return 1
	case QTypeCNAME:
		return 5
	case QTypeTXT:
		return 16
	case QTypeAAAA:
		return 28
	}
	return 0
}

// IPv4 is a pure 4-byte IPv4 address (zero net package dependency).
type IPv4 [4]byte

// String formats ip as dotted decimal.
func (ip IPv4) String() string {
	return fmt.Sprintf("%d.%d.%d.%d", ip[0], ip[1], ip[2], ip[3])
}

// IPv6 is a pure 16-byte IPv6 address (zero net package dependency).
type IPv6 [16]byte

// Record is the sealed sum type of parsed DNS answer records.
//
//sumtype:decl
type Record interface {
	isDNSRecord()
}

// RecordA is an IPv4 A record.
type RecordA struct{ Addr IPv4 }

func (RecordA) isDNSRecord() {}

// RecordAAAA is an IPv6 AAAA record.
type RecordAAAA struct{ Addr IPv6 }

func (RecordAAAA) isDNSRecord() {}

// RecordCNAME is a CNAME target hostname.
type RecordCNAME struct{ Target string }

func (RecordCNAME) isDNSRecord() {}

// RecordTXT is a TXT record's concatenated strings.
type RecordTXT struct{ Value string }

func (RecordTXT) isDNSRecord() {}

// DNSErrorKind categorizes RFC 1035 DNS encoding/parsing errors.
type DNSErrorKind uint8

const (
	// DNSErrBadName indicates an invalid query hostname.
	DNSErrBadName DNSErrorKind = iota + 1
	// DNSErrTruncated indicates a truncated or cut-short packet.
	DNSErrTruncated
	// DNSErrMismatch indicates a response ID, flags, or question mismatch.
	DNSErrMismatch
	// DNSErrLoop indicates more than 16 compression pointer hops.
	DNSErrLoop
	// DNSErrRcode indicates a non-zero DNS error RCODE (other than NXDOMAIN).
	DNSErrRcode
)

// DNSError describes why a DNS query or answer was rejected.
type DNSError struct {
	Kind  DNSErrorKind
	Rcode uint8
}

func (e DNSError) Error() string {
	switch e.Kind {
	case DNSErrBadName:
		return "not a domain name DNS can ask about"
	case DNSErrTruncated:
		return "the answer is cut short"
	case DNSErrMismatch:
		return "the answer doesn't match the question"
	case DNSErrLoop:
		return "too many name pointers"
	case DNSErrRcode:
		return fmt.Sprintf("the name server answered with error %d", e.Rcode)
	}
	return "dns error"
}

// EncodeQuery builds the bytes of a recursive RFC 1035 DNS query for name and qtype.
func EncodeQuery(id uint16, name string, qtype QType) ([]byte, error) {
	trimmed := strings.TrimRight(name, ".")
	if trimmed == "" || len(trimmed) > 253 {
		return nil, DNSError{Kind: DNSErrBadName}
	}
	out := make([]byte, 0, 18+len(trimmed))
	out = binary.BigEndian.AppendUint16(out, id)
	out = append(out, 0x01, 0x00) // RD
	out = append(out, 0, 1, 0, 0, 0, 0, 0, 0)
	for label := range strings.SplitSeq(trimmed, ".") {
		if label == "" || len(label) > 63 {
			return nil, DNSError{Kind: DNSErrBadName}
		}
		for i := range len(label) {
			if label[i] < 0x21 || label[i] > 0x7e {
				return nil, DNSError{Kind: DNSErrBadName}
			}
		}
		out = append(out, byte(len(label)&0x3f))
		out = append(out, label...)
	}
	out = append(out, 0)
	out = binary.BigEndian.AppendUint16(out, qtype.Code())
	out = append(out, 0, 1) // IN
	return out, nil
}

type dnsReader struct {
	b []byte
}

func (r dnsReader) u8(at int) (byte, error) {
	if at < 0 || at >= len(r.b) {
		return 0, DNSError{Kind: DNSErrTruncated}
	}
	return r.b[at], nil
}

func (r dnsReader) u16(at int) (uint16, error) {
	hi, err := r.u8(at)
	if err != nil {
		return 0, err
	}
	lo, err := r.u8(at + 1)
	if err != nil {
		return 0, err
	}
	return uint16(hi)<<8 | uint16(lo), nil
}

func (r dnsReader) slice(at, n int) ([]byte, error) {
	if at < 0 || n < 0 || at > len(r.b) || n > len(r.b)-at {
		return nil, DNSError{Kind: DNSErrTruncated}
	}
	return r.b[at : at+n], nil
}

func (r dnsReader) name(at int) (string, int, error) {
	var labels []string
	pos := at
	end := -1
	hops := 0
	total := 0
	for {
		l, err := r.u8(pos)
		if err != nil {
			return "", 0, err
		}
		switch {
		case l == 0:
			after := pos + 1
			if end >= 0 {
				after = end
			}
			return strings.Join(labels, "."), after, nil
		case l&0xC0 == 0xC0:
			hops++
			if hops > 16 {
				return "", 0, DNSError{Kind: DNSErrLoop}
			}
			ptr16, err := r.u16(pos)
			if err != nil {
				return "", 0, err
			}
			if end < 0 {
				end = pos + 2
			}
			pos = int(ptr16 & 0x3FFF)
		case l&0xC0 != 0:
			return "", 0, DNSError{Kind: DNSErrMismatch}
		default:
			n := int(l)
			total += n + 1
			if total > 255 {
				return "", 0, DNSError{Kind: DNSErrBadName}
			}
			chunk, err := r.slice(pos+1, n)
			if err != nil {
				return "", 0, err
			}
			labels = append(labels, strings.ToLower(string(chunk)))
			pos += 1 + n
		}
	}
}

// ParseAnswer parses the A, AAAA, CNAME, and TXT answer records for name from a
// DNS response matching query id. NXDOMAIN returns an empty slice and nil error.
func ParseAnswer(bytes []byte, id uint16, name string) ([]Record, error) {
	r := dnsReader{b: bytes}
	gotID, err := r.u16(0)
	if err != nil {
		return nil, err
	}
	if gotID != id {
		return nil, DNSError{Kind: DNSErrMismatch}
	}
	flags, err := r.u16(2)
	if err != nil {
		return nil, err
	}
	if flags&0x8000 == 0 {
		return nil, DNSError{Kind: DNSErrMismatch}
	}
	if flags&0x0200 != 0 {
		return nil, DNSError{Kind: DNSErrTruncated}
	}
	rcode := uint8(flags & 0x000F)
	if rcode == 3 {
		return []Record{}, nil
	}
	if rcode != 0 {
		return nil, DNSError{Kind: DNSErrRcode, Rcode: rcode}
	}
	qd, err := r.u16(4)
	if err != nil {
		return nil, err
	}
	an, err := r.u16(6)
	if err != nil {
		return nil, err
	}
	if qd != 1 {
		return nil, DNSError{Kind: DNSErrMismatch}
	}
	want := strings.ToLower(strings.TrimRight(name, "."))
	qname, pos, err := r.name(12)
	if err != nil {
		return nil, err
	}
	if qname != want {
		return nil, DNSError{Kind: DNSErrMismatch}
	}
	if _, err = r.slice(pos, 4); err != nil {
		return nil, err
	}
	pos += 4
	owners := []string{want}
	var out []Record
	for range an {
		owner, after, err := r.name(pos)
		if err != nil {
			return nil, err
		}
		rtype, err := r.u16(after)
		if err != nil {
			return nil, err
		}
		class, err := r.u16(after + 2)
		if err != nil {
			return nil, err
		}
		rdlen16, err := r.u16(after + 8)
		if err != nil {
			return nil, err
		}
		rdlen := int(rdlen16)
		dataAt := after + 10
		data, err := r.slice(dataAt, rdlen)
		if err != nil {
			return nil, err
		}
		pos = dataAt + rdlen
		if class != 1 || !slices.Contains(owners, owner) {
			continue
		}
		switch rtype {
		case 1:
			if rdlen == 4 {
				out = append(out, RecordA{Addr: IPv4{data[0], data[1], data[2], data[3]}})
			}
		case 28:
			if rdlen == 16 {
				var ip IPv6
				copy(ip[:], data)
				out = append(out, RecordAAAA{Addr: ip})
			}
		case 5:
			target, _, err := r.name(dataAt)
			if err != nil {
				return nil, err
			}
			owners = append(owners, target)
			out = append(out, RecordCNAME{Target: target})
		case 16:
			var text []byte
			for i := 0; i < len(data); {
				l := int(data[i])
				if i+1+l > len(data) {
					return nil, DNSError{Kind: DNSErrTruncated}
				}
				text = append(text, data[i+1:i+1+l]...)
				i += 1 + l
			}
			out = append(out, RecordTXT{Value: string(text)})
		}
	}
	return out, nil
}
