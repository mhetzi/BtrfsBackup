package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const receiveEnvelopeMagic = "btrfs-backup-receive\x00"
const responseEnvelopeMagic = "btrfs-backup-response\x00"

const receiveLogTag = "btrfs-backup-receive"
const receiveParentMissingExitCode = 3
const receiveSnapshotExistsExitCode = 4

var errReceiveParentMissing = errors.New("receive parent snapshot is missing")
var errReceiveSnapshotExists = errors.New("receive snapshot already exists")

type ReceiveMetadata struct {
	Version         uint32        `json:"version"`
	Snapshot        string        `json:"snapshot,omitempty"`
	Parent          string        `json:"parent,omitempty"`
	SizeBytes       uint64        `json:"size_bytes,omitempty"`
	TargetPath      string        `json:"target_path"`
	RetainTarget    retain_string `json:"retain_target,omitempty"`
	RetainTargetMin retain_string `json:"retain_target_min,omitempty"`
	UseBuffer       int32         `json:"use_buffer,omitempty"`
	ListSnapshots   bool          `json:"list_snapshots"`
	CleanupTarget   bool          `json:"cleanup_target,omitempty"`
}

type ResponseMetadata struct {
	Version      uint32   `json:"version"`
	SnapshotList []string `json:"ls_snaps,omitempty"`
	Error        string   `json:"error"`
}

func logReceiveError(err error) {
	if err == nil {
		return
	}
	message := err.Error()
	if logErr := exec.Command("logger", "-t", receiveLogTag, "--", message).Run(); logErr != nil {
		fmt.Fprintf(os.Stderr, "log receive error: %v: %v\n", logErr, message)
		errfile, err2 := os.OpenFile("/tmp/btrfsBackup.log", os.O_CREATE|os.O_WRONLY, 0644)
		if err2 != nil {
			fmt.Fprintf(errfile, "log receive error: %v: %v\n", logErr, message)
		}
	}
}

func runReceiveMode(options CLIOptions) error {
	err := receive(options.HostSpawn, options.RestrictPath, nil)
	/* Maybe it reaches the sender, if it is alive and there was some other error */
	if err == nil {
		fmt.Fprintln(os.Stderr, "Receive completed successfully")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		logReceiveError(err)
	}
	return err
}

func validateReceiveTarget(target *Target) error {
	if target.Path == "" || target.Path == "." || target.Path == ".." || !filepath.IsAbs(target.Path) {
		return fmt.Errorf("receive target %q must have an absolute path", target.Name)
	}
	return nil
}

func printReceiveProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	printProgress(sent, total, elapsed, buff_unread, buff_size, "Receive progress")
}

func lsSnapshots(path string) (entries []string, err error) {
	var osent []os.DirEntry
	entries = make([]string, 0)
	err = nil

	osent, err = os.ReadDir(path)
	if err != nil {
		return
	}

	for _, ent := range osent {
		if ent.IsDir() {
			entries = append(entries, ent.Name())
		}
	}
	return
}

func writeResponseEnvelope(output io.Writer, metadata ResponseMetadata) error {
	data, err := json.Marshal(metadata)
	if slices.Index(data, 0) == 0 {
		data = data[1:]
	}
	idx := slices.Index(data, 0)
	if idx != -1 {
		data = data[:idx]
	} else {
		idx = len(data)
	}
	if err != nil {
		return fmt.Errorf("encode receive metadata: %w", err)
	}
	if _, err := io.WriteString(output, responseEnvelopeMagic); err != nil {
		return fmt.Errorf("write receive envelope magic: %w", err)
	}
	if err := binary.Write(output, binary.LittleEndian, uint32(idx)); err != nil {
		return fmt.Errorf("write receive metadata length: %w", err)
	}
	if sent_bytes, err := output.Write(data); err != nil {
		return fmt.Errorf("write receive metadata: %w (sent %d bytes, expected %d)", err, sent_bytes, len(data))
	}
	return nil
}

func receive(hostSpawn bool, restrictPath string, target *Target) error {
	//for {
	errfile, err2 := os.OpenFile("/tmp/btrfsBackup.info.log", os.O_CREATE|os.O_RDWR|os.O_APPEND, 0644)
	if err2 != nil {
		fmt.Fprintf(errfile, "Beginn...\n")
		defer errfile.Close()
		fmt.Fprintf(errfile, "Beginn2\n")
	}
	stream, metadata, err := receiveStream(os.Stdin)
	if err != nil && err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	if metadata == nil || metadata.TargetPath == "" {
		if err2 != nil {
			fmt.Fprintf(errfile, "receive metadata does not contain a target path\n")
		}
		return fmt.Errorf("receive metadata does not contain a target path")
	}
	if target == nil {
		target = &Target{Path: metadata.TargetPath}
	}
	if err := validateReceiveTarget(target); err != nil {
		if err2 != nil {
			fmt.Fprintf(errfile, "err: %v\n", err)
		}
		return err
	}
	if err := validateRestrictedPath(target.Path, restrictPath); err != nil {
		if err2 != nil {
			fmt.Fprintf(errfile, "err: %v\n", err)
		}
		return err
	}

	if metadata.ListSnapshots {
		ls, err := lsSnapshots(target.Path)
		res := ResponseMetadata{
			Version: 1,
		}
		if err != nil {
			res.Error = fmt.Sprintf("lsSnapshots: %v\n", err)
			logReceiveError(err)
		} else {
			res.SnapshotList = ls
		}
		writeResponseEnvelope(os.Stdout, res)
		return nil
	}

	if metadata.CleanupTarget {
		snaps, err := getIncompleteSnapshots(metadata.TargetPath)
		if err != nil {
			fmt.Fprintf(errfile, "getIncompleteSnapshots: %v\n", err)
			logReceiveError(err)
		}
		for _, snap := range snaps {
			if err := deleteSubvolume(snap, hostSpawn); err != nil {
				fmt.Fprintf(errfile, "deleteReceivedSnapshot: %v\n", err)
				logReceiveError(err)
			}
		}
	}

	if metadata.Snapshot == "" {
		if metadata.RetainTarget == "" {
			if err2 != nil {
				fmt.Fprintf(errfile, "receive metadata does not contain a snapshot name\n")
			}
			return fmt.Errorf("receive metadata does not contain a snapshot name")
		}
		return cleanTargetSnapshots(target.Path, metadata.RetainTarget, metadata.RetainTargetMin, hostSpawn)
	}
	if metadata.Parent != "" {
		parentPath, err := receivedSnapshotPath(target.Path, metadata.Parent)
		if err != nil {
			return err
		}
		if _, err := os.Stat(parentPath); err != nil {
			if os.IsNotExist(err) {
				if err2 != nil {
					fmt.Fprintf(errfile, "%v: %q\n", errReceiveParentMissing, metadata.Parent)
				}
				return fmt.Errorf("%v: %q", errReceiveParentMissing, metadata.Parent)
			}
			if err2 != nil {
				fmt.Fprintf(errfile, "check receive parent %q: %v\n", parentPath, err)
			}
			return fmt.Errorf("check receive parent %q: %v", parentPath, err)
		}
	}
	snapshotPath, err := receivedSnapshotPath(target.Path, metadata.Snapshot)
	if err != nil {
		return err
	}
	if _, err := os.Stat(snapshotPath); err == nil {
		return fmt.Errorf("%w: %q", errReceiveSnapshotExists, metadata.Snapshot)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check receive snapshot %q: %w", snapshotPath, err)
	}
	fmt.Fprintf(os.Stderr, "Receiving snapshot %q\n", metadata.Snapshot)
	var command *exec.Cmd
	if hostSpawn {
		command = exec.Command("host-spawn", "-no-pty", "btrfs", "receive", target.Path)
	} else {
		command = exec.Command("btrfs", "receive", target.Path)
	}
	fmt.Printf("RECEIVER: cmd args: %v\n", command.Args)
	if err2 != nil {
		fmt.Fprintf(errfile, "RECEIVER: cmd args: %v\n", command.Args)
	}

	progress := &progressReader{
		reader:   stream,
		total:    metadata.SizeBytes,
		start:    time.Now(),
		progress: printReceiveProgress,
	}

	stdin, err := command.StdinPipe()
	if err != nil {
		return fmt.Errorf("StdinPipe: %w", err)
	}

	err = command.Start()
	if err != nil {
		return fmt.Errorf("Start: %w", err)
	}

	if _, err3 := io.Copy(stdin, progress); err3 != nil {
		if err3 == io.ErrClosedPipe || err3 == io.ErrUnexpectedEOF {
			logReceiveError(errors.Join(fmt.Errorf("Something went wrong while copying between pipes"), err))
			deleteSubvolume(path.Join(target.Path, metadata.Snapshot), hostSpawn)
		}
		return fmt.Errorf("io.Copy: %w", err)
	}

	command.Stderr = os.Stderr
	if err := command.Wait(); err != nil {
		cleanupErr := deleteSubvolume(snapshotPath, hostSpawn)
		if cleanupErr != nil {
			if err2 != nil {
				fmt.Fprintf(errfile, "err: %v\n", errors.Join(fmt.Errorf("btrfs receive into %q: %w", target.Path, err), cleanupErr))
			}
			return errors.Join(fmt.Errorf("btrfs receive into %q: %w", target.Path, err), cleanupErr)
		}
		if err2 != nil {
			fmt.Fprintf(errfile, "btrfs receive into %q: %v\n", target.Path, err)
		}
		return fmt.Errorf("btrfs receive into %q: %v", target.Path, err)
	}
	if metadata.RetainTarget != "" {
		if err := cleanTargetSnapshots(target.Path, metadata.RetainTarget, metadata.RetainTargetMin, hostSpawn); err != nil {
			return err
		}
	}
	//}
	return nil
}

func validateRestrictedPath(targetPath, restrictPath string) error {
	if restrictPath == "" {
		return nil
	}
	if !filepath.IsAbs(restrictPath) {
		return fmt.Errorf("restrict path must be absolute")
	}
	restrictPath = filepath.Clean(restrictPath)
	targetPath = filepath.Clean(targetPath)
	relative, err := filepath.Rel(restrictPath, targetPath)
	if err != nil {
		return fmt.Errorf("compare receive and restrict paths: %w", err)
	}
	if relative == ".." || filepath.IsAbs(relative) || len(relative) >= 3 && relative[:3] == ".."+string(filepath.Separator) {
		return fmt.Errorf("receive target %q is outside restriction %q", targetPath, restrictPath)
	}
	return nil
}

func receivedSnapshotPath(targetPath, snapshotName string) (string, error) {
	if snapshotName == "." || snapshotName == ".." || filepath.Base(snapshotName) != snapshotName {
		return "", fmt.Errorf("invalid received snapshot name %q", snapshotName)
	}
	return filepath.Join(targetPath, snapshotName), nil
}

func deleteSubvolume(snapshotPath string, hostSpawn bool) error {
	var command *exec.Cmd
	if hostSpawn {
		command = exec.Command("host-spawn", "-no-pty", "btrfs", "subvolume", "delete", snapshotPath)
	} else {
		command = exec.Command("btrfs", "subvolume", "delete", snapshotPath)
	}
	command.Stdout = io.Discard
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("cleanup incomplete received snapshot %q: %w", snapshotPath, err)
	}
	return nil
}

// receiveStream consumes the project envelope and returns the raw
// btrfs stream for btrfs receive. Raw btrfs streams remain supported.
func receiveStream(input io.Reader) (*bufio.Reader, *ReceiveMetadata, error) {
	reader := bufio.NewReader(input)

	prefix, err := reader.Peek(len(receiveEnvelopeMagic))
	if err != nil && err != io.EOF {
		return nil, nil, fmt.Errorf("read receive envelope: %w", err)
	} else if err == io.EOF {
		return nil, nil, err
	}
	if string(prefix) != receiveEnvelopeMagic {
		return nil, nil, fmt.Errorf("missing receive envelope")
	}
	if _, err := io.ReadFull(reader, make([]byte, len(receiveEnvelopeMagic))); err != nil {
		return nil, nil, fmt.Errorf("read receive envelope magic: %w", err)
	}
	var metadataLength uint32
	if err := binary.Read(reader, binary.LittleEndian, &metadataLength); err != nil {
		return nil, nil, fmt.Errorf("read receive metadata length: %w", err)
	}
	if metadataLength == 0 || metadataLength > 1<<20 {
		return nil, nil, fmt.Errorf("invalid receive metadata length %d", metadataLength)
	}
	metadataBytes := make([]byte, metadataLength)
	if _, err := io.ReadFull(reader, metadataBytes); err != nil {
		return nil, nil, fmt.Errorf("read receive metadata: %w", err)
	}
	var metadata ReceiveMetadata
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		return nil, nil, fmt.Errorf("decode receive metadata: %w", err)
	}
	if metadata.Version != 1 {
		return nil, nil, fmt.Errorf("unsupported receive metadata version %d", metadata.Version)
	}

	if metadata.SizeBytes > 0 {
		reader = bufio.NewReaderSize(reader, int(metadata.SizeBytes))
	}

	return reader, &metadata, nil
}

func getIncompleteSnapshots(targetPath string) (snapshots []string, err error) {
	snapshots = nil
	err = nil

	entries, err := lsSnapshots(targetPath)
	if err != nil {
		return
	}

	snapshots = make([]string, 0, len(entries))
	for _, entry := range entries {
		var infos []*SubvolumeInfo
		infos, err = getSubvolumeInfos(entry)
		if err != nil {
			return
		}
		for _, info := range infos {
			if info.ReceivedUUID == "" || info.ReceivedUUID == "-" || !strings.Contains(info.Flags, "readonly") {
				snapshots = append(snapshots, info.Name)
			}
		}
	}
	return
}
