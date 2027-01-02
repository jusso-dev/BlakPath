package storage

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	clamChunkSize      = 64 * 1024
	defaultScanTimeout = 30 * time.Second
	defaultPingTimeout = 2 * time.Second
	defaultVerTimeout  = 5 * time.Second
	maxClamdReplyBytes = 16 * 1024
)

var (
	// ErrClamAVUnavailable indicates clamd could not be reached, timed out, or
	// closed before returning a definitive verdict. Callers MUST fail secure.
	ErrClamAVUnavailable = errors.New("CLAMAV_UNAVAILABLE")
	// ErrClamAVProtocol indicates clamd returned ERROR or an unrecognised reply.
	// Callers MUST fail secure.
	ErrClamAVProtocol = errors.New("CLAMAV_PROTOCOL_ERROR")

	clamErrorRe = regexp.MustCompile(`\bERROR\b`)
	clamFoundRe = regexp.MustCompile(`\bFOUND\b`)
	clamOKRe    = regexp.MustCompile(`\bOK\b`)
	clamSigRe   = regexp.MustCompile(`:\s*(.+?)\s+FOUND$`)
)

// ScanVerdict is a definitive ClamAV verdict. Only produced when clamd
// explicitly replies OK or FOUND.
type ScanVerdict struct {
	Clean     bool
	Signature string
}

// ParseClamdResponse parses a raw clamd INSTREAM reply into a definitive
// verdict. It fails closed (returns an error) on any empty, ERROR, or
// unrecognised reply.
func ParseClamdResponse(raw string) (ScanVerdict, error) {
	reply := strings.TrimSpace(strings.ReplaceAll(raw, "\x00", ""))
	if reply == "" {
		return ScanVerdict{}, fmt.Errorf("%w: empty reply from clamd", ErrClamAVProtocol)
	}
	if clamErrorRe.MatchString(reply) {
		return ScanVerdict{}, fmt.Errorf("%w: clamd error reply: %s", ErrClamAVProtocol, reply)
	}
	if clamFoundRe.MatchString(reply) {
		sig := "unknown"
		if m := clamSigRe.FindStringSubmatch(reply); len(m) == 2 && m[1] != "" {
			sig = m[1]
		}
		return ScanVerdict{Clean: false, Signature: sig}, nil
	}
	if clamOKRe.MatchString(reply) {
		return ScanVerdict{Clean: true}, nil
	}
	return ScanVerdict{}, fmt.Errorf("%w: unrecognised clamd reply: %s", ErrClamAVProtocol, reply)
}

func effectiveDeadline(ctx context.Context, timeout time.Duration) time.Time {
	d := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(d) {
		return ctxDeadline
	}
	return d
}

func dialClamd(ctx context.Context, host string, port int, timeout time.Duration) (net.Conn, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("%w: clamd connection error: %v", ErrClamAVUnavailable, err)
	}
	return conn, nil
}

func readNullTerminated(conn net.Conn) (string, error) {
	lr := io.LimitReader(conn, maxClamdReplyBytes)
	br := bufio.NewReader(lr)
	line, err := br.ReadString(0)
	if err != nil {
		return "", err
	}
	return line, nil
}

// ScanStream streams r to clamd over TCP using the zINSTREAM protocol
// (zINSTREAM\0 followed by 64 KiB chunks prefixed with a 4-byte big-endian
// length, terminated by 4 zero bytes). Fails secure on any I/O error, timeout,
// context cancellation, or protocol error.
func ScanStream(ctx context.Context, host string, port int, r io.Reader, timeout time.Duration) (ScanVerdict, error) {
	if r == nil {
		return ScanVerdict{}, fmt.Errorf("%w: nil scan reader", ErrClamAVUnavailable)
	}
	if timeout <= 0 {
		timeout = defaultScanTimeout
	}

	conn, err := dialClamd(ctx, host, port, timeout)
	if err != nil {
		return ScanVerdict{}, err
	}
	defer conn.Close()

	// Propagate context cancellation into socket I/O immediately.
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	if err := conn.SetDeadline(effectiveDeadline(ctx, timeout)); err != nil {
		return ScanVerdict{}, fmt.Errorf("%w: set deadline: %v", ErrClamAVUnavailable, err)
	}

	type readResult struct {
		reply string
		err   error
	}
	replyCh := make(chan readResult, 1)
	go func() {
		reply, err := readNullTerminated(conn)
		replyCh <- readResult{reply: reply, err: err}
	}()

	writeErr := streamToClamd(ctx, conn, r, timeout)

	if writeErr != nil {
		// clamd may close after an early rejection (e.g. size limit) while we
		// are still writing; prefer an already-received clamd reply if present.
		select {
		case res := <-replyCh:
			if res.err == nil {
				return ParseClamdResponse(res.reply)
			}
		case <-time.After(100 * time.Millisecond):
			_ = conn.SetDeadline(time.Now())
			res := <-replyCh
			if res.err == nil {
				return ParseClamdResponse(res.reply)
			}
		}
		return ScanVerdict{}, fmt.Errorf("%w: %v", ErrClamAVUnavailable, writeErr)
	}

	res := <-replyCh
	if res.err != nil {
		if ctx.Err() != nil {
			return ScanVerdict{}, fmt.Errorf("%w: %v", ErrClamAVUnavailable, ctx.Err())
		}
		return ScanVerdict{}, fmt.Errorf("%w: clamd closed or timed out before replying: %v", ErrClamAVUnavailable, res.err)
	}
	return ParseClamdResponse(res.reply)
}

func streamToClamd(ctx context.Context, conn net.Conn, r io.Reader, timeout time.Duration) error {
	if _, err := conn.Write([]byte("zINSTREAM\x00")); err != nil {
		return err
	}

	buf := make([]byte, clamChunkSize)
	var header [4]byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := r.Read(buf)
		if n > 0 {
			if err := conn.SetDeadline(effectiveDeadline(ctx, timeout)); err != nil {
				return err
			}
			binary.BigEndian.PutUint32(header[:], uint32(n))
			if _, err := conn.Write(header[:]); err != nil {
				return err
			}
			if _, err := conn.Write(buf[:n]); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("source stream read failed: %w", readErr)
		}
	}

	// Terminate INSTREAM with a 4-byte zero-length chunk.
	var zero [4]byte
	if _, err := conn.Write(zero[:]); err != nil {
		return err
	}
	return nil
}

func clamdTextCommand(ctx context.Context, host string, port int, command string, timeout time.Duration) (string, error) {
	conn, err := dialClamd(ctx, host, port, timeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	if err := conn.SetDeadline(effectiveDeadline(ctx, timeout)); err != nil {
		return "", fmt.Errorf("%w: set deadline: %v", ErrClamAVUnavailable, err)
	}
	if _, err := conn.Write([]byte("z" + command + "\x00")); err != nil {
		return "", fmt.Errorf("%w: write %s: %v", ErrClamAVUnavailable, command, err)
	}
	reply, err := readNullTerminated(conn)
	if err != nil {
		return "", fmt.Errorf("%w: read %s reply: %v", ErrClamAVUnavailable, command, err)
	}
	return strings.TrimSpace(strings.ReplaceAll(reply, "\x00", "")), nil
}

// Ping checks clamd reachability using zPING\0 and expects a PONG reply.
func Ping(ctx context.Context, host string, port int) error {
	reply, err := clamdTextCommand(ctx, host, port, "PING", defaultPingTimeout)
	if err != nil {
		return err
	}
	if !strings.Contains(reply, "PONG") {
		return fmt.Errorf("%w: unexpected PING reply: %s", ErrClamAVProtocol, reply)
	}
	return nil
}

// Version queries the clamd daemon version and signature database string via zVERSION\0.
func Version(ctx context.Context, host string, port int) (string, error) {
	reply, err := clamdTextCommand(ctx, host, port, "VERSION", defaultVerTimeout)
	if err != nil {
		return "", err
	}
	if reply == "" {
		return "", fmt.Errorf("%w: empty VERSION reply", ErrClamAVProtocol)
	}
	return reply, nil
}
