package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func sendSnapshot(volume Volume, index int, snapshots []snapshotEntry, target Target) error {
	snap_path := snapshots[index].path
	parent := ""

	if index > 0 {
		parent = snapshots[index-1].path
	}

	if snap_path == "" || !filepath.IsAbs(snap_path) {
		return fmt.Errorf("invalid snapshot path %q", snap_path)
	}
	if target.Path == "" || !filepath.IsAbs(target.Path) {
		return fmt.Errorf("target path must be absolute")
	}

	fmt.Printf("Found Parent %s for Snapshot %s\n", parent, snap_path)
	err := sendSnapshotWithParent(volume, snap_path, target, parent)
	if parent != "" && isMissingReceiveParent(err) {
		fmt.Fprintf(os.Stderr, "Receive parent %q is missing; retrying full snapshot\n", filepath.Base(parent))
		return sendSnapshotWithParent(volume, snap_path, target, "")
	}
	return err
}

func sendSnapshotWithParent(volume Volume, snapshot string, target Target, parent string) error {
	snapshotName := filepath.Base(snapshot)
	if snapshotName == "." || snapshotName == "" {
		// Fallback to the basename of the full path if Base() fails us
		snapshotName = snapshot
	}

	parentName := ""
	if parent != "" {
		parentName = filepath.Base(parent)
		if parentName == "." {
			parentName = "" // Explicitly treat '.' parent as no parent for metadata
		}
	}
	metadata := ReceiveMetadata{
		Version:         1,
		Snapshot:        snapshotName,
		Parent:          parentName,
		TargetPath:      target.Path,
		RetainTarget:    volume.RetainTarget,
		RetainTargetMin: volume.RetainTargetMin,
	}
	if volume.CacheSizeDiff {
		cachedSize, err := loadCachedSnapshotSize(snapshot)
		if err != nil {
			return err
		}
		metadata.SizeBytes = cachedSize
	}
	start := time.Now()
	sender := btrfsSnapshotSendCommand(parent, snapshot, volume.CompressStream)
	fmt.Printf("btrfs cmd: %v\n", sender.Args)
	sender.Stderr = os.Stderr
	//sender.Stderr = io.Discard
	sendOutput, err := sender.StdoutPipe()
	if err != nil {
		return fmt.Errorf("create btrfs send pipe: %w", err)
	}

	receiver, receiverInput, _, err := receiveCommand(target)
	if err != nil {
		return err
	}
	receiver.Stderr = os.Stderr
	receiver.Stdout = os.Stdout
	if err := sender.Start(); err != nil {
		return fmt.Errorf("start btrfs send: %w", err)
	}
	if err := receiver.Start(); err != nil {
		_ = sender.Process.Kill()
		_ = sender.Wait()
		return fmt.Errorf("start receive command: %w", err)
	}

	var copyErr error
	if target.Remote {
		fmt.Printf("Writing receive envelope (%v)...\n", metadata)
		copyErr = writeReceiveEnvelope(receiverInput, metadata)
	}
	if copyErr == nil {
		reader := io.Reader(sendOutput)
		var bufread *bufio.Reader
		if metadata.UseBuffer > 0 {
			bufread = bufio.NewReaderSize(reader, int(metadata.UseBuffer))
		} else {
			bufread = bufio.NewReader(reader)
		}
		if metadata.SizeBytes != 0 {
			reader = &progressReader{
				reader:   bufread,
				total:    metadata.SizeBytes,
				start:    start,
				progress: printSendProgress,
			}
		}
		_, copyErr = io.Copy(receiverInput, reader)
	}
	closeErr := receiverInput.Close()
	sendErr := sender.Wait()
	receiveErr := receiver.Wait()
	if isMissingReceiveParent(receiveErr) {
		return fmt.Errorf("receive command: %w", receiveErr)
	}
	if copyErr != nil {
		return fmt.Errorf("send stream: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close receive stream: %w", closeErr)
	}
	if sendErr != nil {
		return fmt.Errorf("btrfs send: %w", sendErr)
	}
	if receiveErr != nil {
		return fmt.Errorf("receive command: %w", receiveErr)
	}
	if !target.Remote && volume.RetainTarget != "" {
		if err := cleanTargetSnapshots(target.Path, volume.RetainTarget, volume.RetainTargetMin, false); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "Snapshot %q sent in %s\n", snapshot, formatDuration(time.Since(start)))
	return nil
}

func isMissingReceiveParent(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == receiveParentMissingExitCode
}

func isExistingReceiveSnapshot(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == receiveSnapshotExistsExitCode
}

func btrfsSnapshotSendCommand(parent, snapshot string, compress_stream bool) *exec.Cmd {
	args := []string{"send"}
	if compress_stream {
		args = append(args, "--compressed-data")
	}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return exec.Command("btrfs", append(args, snapshot)...)
}

func read_response(reader *bufio.Reader) (*ResponseMetadata, error) {

	prefix, err := reader.Peek(len(responseEnvelopeMagic))
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("read response envelope: %w", err)
	} else if err == io.EOF {
		return nil, err
	}
	if string(prefix) != responseEnvelopeMagic {
		return nil, fmt.Errorf("missing response envelope")
	}
	if read_bytes, err := io.ReadFull(reader, make([]byte, len(receiveEnvelopeMagic))); err != nil {
		return nil, fmt.Errorf("read response envelope magic: %w", err)
	} else if read_bytes != len(receiveEnvelopeMagic) {
		return nil, fmt.Errorf("read response envelope magic: expected %d bytes, got %d", len(receiveEnvelopeMagic), read_bytes)
	}
	var metadataLength uint32
	if err := binary.Read(reader, binary.LittleEndian, &metadataLength); err != nil {
		return nil, fmt.Errorf("read response metadata length: %w", err)
	}
	if metadataLength == 0 || metadataLength > 1<<20 {
		return nil, fmt.Errorf("invalid response metadata length %d", metadataLength)
	}
	metadataBytes := make([]byte, metadataLength)
	read_bytes, err := io.ReadFull(reader, metadataBytes)
	if len(metadataBytes) > 1 && metadataBytes[0] == 0 {
		metadataBytes = metadataBytes[1:]
	}
	idx := bytes.Index(metadataBytes, []byte{0})
	if idx != -1 {
		metadataBytes = metadataBytes[:idx]
	}
	var metadata ResponseMetadata
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		return nil, fmt.Errorf("decode response metadata: %w | read %d bytes [%v] | expected %d", err, read_bytes, metadataBytes[:read_bytes], metadataLength)
	}
	if metadata.Version != 1 {
		return nil, fmt.Errorf("unsupported response metadata version %d", metadata.Version)
	}

	return &metadata, nil
}

func remoteTargetSnaphotExists(volume Volume, target Target, snapshotName string, lsCache *[]string) error {
	if target.Username == "" || target.Host == "" {
		return fmt.Errorf("remote target requires username and host")
	}

	metadata := ReceiveMetadata{
		Version:         1,
		ListSnapshots:   true,
		TargetPath:      target.Path,
		Snapshot:        filepath.Base(snapshotName),
		Parent:          filepath.Base(""),
		RetainTarget:    volume.RetainTarget,
		RetainTargetMin: volume.RetainTargetMin,
	}

	receiver, receiverInput, receiverOutput, err := receiveCommand(target)
	if err != nil {
		return err
	}
	receiver.Stderr = os.Stderr

	if err := receiver.Start(); err != nil {
		return fmt.Errorf("start receive command: %w", err)
	}
	bufread := bufio.NewReader(receiverOutput)

	if err := writeReceiveEnvelope(receiverInput, metadata); err != nil {
		return err
	}

	resp, err := read_response(bufread)

	if err != nil {
		return err
	}

	fmt.Println("receiver.wait()")
	err = receiver.Wait()
	if err != nil {
		fmt.Printf("receiver.Wait: %v\n", err)
		return err
	}

	if lsCache == nil {
		return fmt.Errorf("Target Snapshotlist cache is nil")
	}
	//	if resp.SnapshotList != nil {
	//		fmt.Printf("resp.SnapshotList %v", resp.SnapshotList)
	//	}
	*lsCache = resp.SnapshotList
	return nil
}

func targetSnapshotExists(volume Volume, target Target, snapshotName string, lsCache *[]string) (bool, error) {
	if snapshotName == "" || filepath.Base(snapshotName) != snapshotName {
		return false, fmt.Errorf("invalid target snapshot name %q", snapshotName)
	}
	snapshotPath := filepath.Join(target.Path, snapshotName)
	if !target.Remote {
		_, err := os.Stat(snapshotPath)
		if err == nil {
			return true, nil
		}
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("check target snapshot %q: %w", snapshotPath, err)
	}
	if len(*lsCache) == 0 {
		fmt.Printf("Target Snapshotlist cache is empty, fetching from remote...\n")
		if err := remoteTargetSnaphotExists(volume, target, snapshotName, lsCache); err != nil {
			fmt.Printf("remoteTargetSnaphotExists: %v\n", err)
			return false, err
		}
	}
	fmt.Printf("Checking target snapshot %q in cache %v...\n", snapshotPath, *lsCache)

	return slices.Contains(*lsCache, snapshotName), nil
}

type progressReader struct {
	reader   *bufio.Reader
	total    uint64
	sent     uint64
	start    time.Time
	last     time.Time
	progress func(uint64, uint64, time.Duration, int, int)
}

func (reader *progressReader) Read(buffer []byte) (int, error) {
	count, err := reader.reader.Read(buffer)
	reader.sent += uint64(count)
	now := time.Now()
	if reader.progress != nil && (reader.last.IsZero() || now.Sub(reader.last) >= time.Second || err == io.EOF) {
		reader.last = now
		reader.progress(reader.sent, reader.total, now.Sub(reader.start), reader.reader.Buffered(), reader.reader.Size())
	}
	return count, err
}

func printProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int, prepend string) {
	if elapsed <= 0 {
		return
	}
	percent := float64(sent) * 100 / float64(total)
	speed := uint64(float64(sent) / elapsed.Seconds())
	fmt.Fprintf(
		os.Stderr, "%s: %s / %s (%3.2f%%), speed %s/s Buff[%s | %s]\n",
		prepend,
		formatBytes(sent),
		formatBytes(total),
		percent,
		formatBytes(speed),
		formatBytes(uint64(buff_unread)),
		formatBytes(uint64(buff_size)),
	)
}

func printSendProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	printProgress(sent, total, elapsed, buff_unread, buff_size, "Send progress")
}

func loadCachedSnapshotSize(snapshot string) (uint64, error) {
	data, err := os.ReadFile(snapshot + ".size")
	if err != nil {
		return 0, fmt.Errorf("read snapshot size cache %q: %w", snapshot+".size", err)
	}
	return parseCachedSize(string(data))
}

func parseCachedSize(value string) (uint64, error) {
	value = strings.ReplaceAll(value, "\n", "")
	fields := strings.Fields(value)
	if len(fields) == 1 {
		bytes, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid cached size %q", value)
		}
		return bytes, nil
	}
	if len(fields) != 2 {
		return 0, fmt.Errorf("invalid cached size %q", value)
	}
	parts := strings.Split(fields[0], ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("invalid cached size %q", value)
	}
	whole, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid cached size %q", value)
	}
	unit := map[string]uint64{"B": 1, "KB": 1024, "MB": 1024 * 1024, "GB": 1024 * 1024 * 1024}[fields[1]]
	if unit == 0 {
		return 0, fmt.Errorf("invalid cached size unit in %q", value)
	}
	if whole > ^uint64(0)/unit {
		return 0, fmt.Errorf("cached size overflows uint64")
	}
	result := whole * unit
	if len(parts) == 2 {
		if parts[1] == "" || unit == 1 {
			return 0, fmt.Errorf("invalid cached size fraction in %q", value)
		}
		fraction := new(big.Int)
		if _, ok := fraction.SetString(parts[1], 10); !ok {
			return 0, fmt.Errorf("invalid cached size fraction in %q", value)
		}
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(len(parts[1]))), nil)
		fraction.Mul(fraction, new(big.Int).SetUint64(unit))
		fraction.Quo(fraction, scale)
		if !fraction.IsUint64() || ^uint64(0)-result < fraction.Uint64() {
			return 0, fmt.Errorf("cached size overflows uint64")
		}
		result += fraction.Uint64()
	}
	return result, nil
}

func receiveCommand(target Target) (*exec.Cmd, io.WriteCloser, io.ReadCloser, error) {
	if target.Remote {
		if target.Username == "" || target.Host == "" {
			return nil, nil, nil, fmt.Errorf("remote target requires username and host")
		}
		address := target.Username + "@" + target.Host
		args := []string{"-T"}
		if target.Port != 0 {
			args = append(args, "-p", strconv.FormatUint(uint64(target.Port), 10))
		}
		if target.Key != "" {
			args = append(args, "-i", target.Key)
		}
		args = append(args, address)
		command := exec.Command("ssh", args...)
		input, err := command.StdinPipe()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("create stdin pipe: %w", err)
		}
		stdout, err := command.StdoutPipe()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("create stdout pipe: %w", err)
		}
		return command, input, stdout, nil
	}
	command := exec.Command("btrfs", "receive", target.Path)
	input, err := command.StdinPipe()
	return command, input, nil, err
}

func writeReceiveEnvelope(output io.Writer, metadata ReceiveMetadata) error {
	data, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode receive metadata: %w", err)
	}
	if _, err := io.WriteString(output, receiveEnvelopeMagic); err != nil {
		return fmt.Errorf("write receive envelope magic: %w", err)
	}
	if err := binary.Write(output, binary.LittleEndian, uint32(len(data))); err != nil {
		return fmt.Errorf("write receive metadata length: %w", err)
	}
	var count int
	if count, err = output.Write(data); err != nil {
		return fmt.Errorf("write receive metadata: %w", err)
	}
	fmt.Printf("Wrote %d bytes of receive envelope (%v)...\n", count, data)
	return nil
}

func formatDuration(duration time.Duration) string {
	if duration < time.Second {
		return fmt.Sprintf("%d ms", duration.Milliseconds())
	}
	return duration.Round(time.Millisecond).String()
}
