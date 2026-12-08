package e2e

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// GpgMessage represents a binary GPGNet frame.
type GpgMessage struct {
	Command string
	Args    []any
}

// EncodeGpgMessage serializes a GPGNet frame using Forged Alliance's binary framing.
func EncodeGpgMessage(m GpgMessage) ([]byte, error) {
	if len(m.Args) > 4096 {
		return nil, fmt.Errorf("too many GPGNet args: %d", len(m.Args))
	}
	var out []byte
	out = binary.LittleEndian.AppendUint32(out, uint32(len(m.Command)))
	out = append(out, m.Command...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(m.Args)))
	for _, a := range m.Args {
		switch v := a.(type) {
		case int:
			out = append(out, 0)
			out = binary.LittleEndian.AppendUint32(out, uint32(int32(v)))
		case int32:
			out = append(out, 0)
			out = binary.LittleEndian.AppendUint32(out, uint32(v))
		case string:
			out = append(out, 1)
			out = binary.LittleEndian.AppendUint32(out, uint32(len(v)))
			out = append(out, v...)
		default:
			return nil, fmt.Errorf("unsupported GPGNet arg type %T", a)
		}
	}
	return out, nil
}

// ReadGpgMessage reads one binary GPGNet frame from r.
func ReadGpgMessage(r *bufio.Reader) (GpgMessage, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return GpgMessage{}, err
	}
	cmdLen := binary.LittleEndian.Uint32(lenBuf[:])
	if cmdLen > 1024 {
		return GpgMessage{}, fmt.Errorf("oversized GPGNet command: %d", cmdLen)
	}
	cmdBuf := make([]byte, cmdLen)
	if _, err := io.ReadFull(r, cmdBuf); err != nil {
		return GpgMessage{}, err
	}
	var argCountBuf [4]byte
	if _, err := io.ReadFull(r, argCountBuf[:]); err != nil {
		return GpgMessage{}, err
	}
	argCount := binary.LittleEndian.Uint32(argCountBuf[:])
	if argCount > 4096 {
		return GpgMessage{}, fmt.Errorf("too many GPGNet args: %d", argCount)
	}
	args := make([]any, 0, argCount)
	for i := uint32(0); i < argCount; i++ {
		tag, err := r.ReadByte()
		if err != nil {
			return GpgMessage{}, err
		}
		if tag == 0 {
			var intBuf [4]byte
			if _, err := io.ReadFull(r, intBuf[:]); err != nil {
				return GpgMessage{}, err
			}
			args = append(args, int32(binary.LittleEndian.Uint32(intBuf[:])))
		} else if tag == 1 || tag == 2 {
			var strLenBuf [4]byte
			if _, err := io.ReadFull(r, strLenBuf[:]); err != nil {
				return GpgMessage{}, err
			}
			strLen := binary.LittleEndian.Uint32(strLenBuf[:])
			if strLen > 1024*1024 {
				return GpgMessage{}, errors.New("oversized GPGNet string arg")
			}
			strBuf := make([]byte, strLen)
			if _, err := io.ReadFull(r, strBuf); err != nil {
				return GpgMessage{}, err
			}
			args = append(args, string(strBuf))
		} else {
			return GpgMessage{}, fmt.Errorf("unknown GPGNet arg tag: %d", tag)
		}
	}
	return GpgMessage{Command: string(cmdBuf), Args: args}, nil
}
