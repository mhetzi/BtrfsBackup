package btrfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleMountInfo = `67 53 259:4 / /boot rw,relatime shared:204 - ext4 /dev/nvme0n1p2 rw,seclabel
77 62 0:38 /BigData /run/media/Data rw,noatime shared:210 - btrfs /dev/dm-1 rw,seclabel,ssd,space_cache=v2,subvolid=260,subvol=/BigData
83 62 0:38 / /run/media/SSD rw,noatime shared:216 - btrfs /dev/dm-1 rw,seclabel,ssd,space_cache=v2,subvolid=5,subvol=/
89 53 0:61 / /tmp rw,nosuid,nodev shared:222 - tmpfs tmpfs rw,seclabel,size=16335680k,nr_inodes=1048576,inode64,usrquota
157 53 0:38 /var /var rw,noatime shared:228 - btrfs /dev/dm-1 rw,seclabel,ssd,space_cache=v2,subvolid=256,subvol=/var
274 67 259:2 / /boot/efi rw,relatime shared:234 - vfat /dev/nvme0n1p1 rw,fmask=0077,dmask=0077,codepage=437,iocharset=ascii,shortname=winnt,errors=remount-ro
280 157 0:38 /home /var/home rw,noatime shared:240 - btrfs /dev/dm-1 rw,seclabel,ssd,space_cache=v2,subvolid=257,subvol=/home
`

func TestFindMountInfoFromReader(t *testing.T) {
	mount, dev, devPath, err := FindMountInfoFromReader(strings.NewReader(sampleMountInfo), "/run/media/SSD/BigData/foo/bar")
	if err != nil {
		t.Fatal(err)
	}

	if mount != "/run/media/SSD" {
		t.Fatalf("mount = %q, want %q", mount, "/run/media/SSD")
	}
	if dev != "0:38" {
		t.Fatalf("dev = %q, want %q", dev, "0:38")
	}
	if devPath != "/dev/dm-1" {
		t.Fatalf("devPath = %q, want %q", devPath, "/dev/dm-1")
	}

	_, err = resolveDevPath(devPath)
	if err != nil {
		t.Fatal(err)
	}

}

func TestTargetLockPathForIdentity(t *testing.T) {
	uuidPath := targetLockPathForIdentity("filesystem-uuid", "/mnt/backup")
	if want := filepath.Join(os.TempDir(), "btrfs-backup-filesystem-uuid.lock"); uuidPath != want {
		t.Fatalf("UUID lock path = %q, want %q", uuidPath, want)
	}

	fallback := targetLockPathForIdentity("", "/mnt/backup")
	if fallback != targetLockPathForIdentity("", "/mnt/backup") {
		t.Fatal("mountpoint fallback lock path is not stable")
	}
	if fallback == targetLockPathForIdentity("", "/mnt/other") {
		t.Fatal("different mountpoints share a fallback lock path")
	}
	if !strings.HasPrefix(filepath.Base(fallback), "btrfs-backup-mount-") || !strings.HasSuffix(fallback, ".lock") {
		t.Fatalf("fallback lock path has no identity: %q", fallback)
	}
}
