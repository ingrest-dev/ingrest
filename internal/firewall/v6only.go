package firewall

import (
	"encoding/binary"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	diagReqLen    = 56
	diagMsgLen    = 72
	diagIfAt      = 40
	diagInodeAt   = 68
	diagSkV6Only  = 11
	tcpListen     = 10
	tcpClose      = 7
	diagRecvBytes = 1 << 16
)

type sockDiag struct {
	v6only  bool
	known   bool
	ifindex uint32
}

func diagSockets() (map[string]sockDiag, error) {
	out := map[string]sockDiag{}
	var errs []error
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		for _, q := range []struct {
			proto  uint8
			states uint32
		}{{unix.IPPROTO_TCP, 1 << tcpListen}, {unix.IPPROTO_UDP, 1 << tcpClose}} {
			errs = append(errs, diagDump(family, q.proto, q.states, out))
		}
	}
	return out, errors.Join(errs...)
}

func diagDump(family, proto uint8, states uint32, out map[string]sockDiag) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	tv := unix.Timeval{Sec: 2}
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		return err
	}
	const reqLen = unix.NLMSG_HDRLEN + diagReqLen
	req := make([]byte, reqLen)
	ne := binary.NativeEndian
	ne.PutUint32(req[0:], reqLen)
	ne.PutUint16(req[4:], unix.SOCK_DIAG_BY_FAMILY)
	ne.PutUint16(req[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	ne.PutUint32(req[8:], 1)
	body := req[unix.NLMSG_HDRLEN:]
	body[0], body[1] = family, proto
	ne.PutUint32(body[4:], states)
	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, diagRecvBytes)
	for {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			return err
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, m := range msgs {
			switch m.Header.Type {
			case unix.NLMSG_DONE:
				return nil
			case unix.NLMSG_ERROR:
				if len(m.Data) >= 4 {
					if code := ne.Uint32(m.Data); code != 0 {
						return unix.Errno(^code + 1)
					}
				}
				return errors.New("sock_diag error")
			case unix.SOCK_DIAG_BY_FAMILY:
				if inode, d, ok := parseDiag(m.Data); ok {
					out[inode] = d
				}
			}
		}
	}
}

func parseDiag(data []byte) (string, sockDiag, bool) {
	if len(data) < diagMsgLen {
		return "", sockDiag{}, false
	}
	ne := binary.NativeEndian
	inode := strconv.FormatUint(uint64(ne.Uint32(data[diagInodeAt:])), 10)
	d := sockDiag{ifindex: ne.Uint32(data[diagIfAt:])}
	attrs := data[diagMsgLen:]
	for len(attrs) >= unix.SizeofRtAttr {
		l, t := int(ne.Uint16(attrs[0:])), ne.Uint16(attrs[2:])
		if l < unix.SizeofRtAttr || l > len(attrs) {
			break
		}
		if t == diagSkV6Only && l > unix.SizeofRtAttr {
			d.v6only, d.known = attrs[unix.SizeofRtAttr] != 0, true
			break
		}
		attrs = attrs[min(len(attrs), (l+unix.RTA_ALIGNTO-1)&^(unix.RTA_ALIGNTO-1)):]
	}
	return inode, d, true
}

func bindV6Only(proc string) bool {
	raw, err := os.ReadFile(proc + "/sys/net/ipv6/bindv6only")
	return err == nil && strings.TrimSpace(string(raw)) == "1"
}
