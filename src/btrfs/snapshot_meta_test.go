package btrfs

import (
	"reflect"
	"testing"
)

func TestParseBtrfsSubvolumeShow(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want *SubvolumeInfo
	}{
		{
			name: "snapshot with list",
			in: `Wurzel
	Name: 			Wurzel
	UUID: 			6840cf16-56a9-e949-8c84-8dc5d50981c6
	Parent UUID: 		-
	Received UUID: 		-
	Creation time: 		2019-08-26 14:58:59 +0200
	Subvolume ID: 		256
	Generation: 		212034270
	Gen at creation: 	6
	Parent ID: 		5
	Top level ID: 		5
	Flags: 			-
	Send transid: 		0
	Send time: 		2019-08-26 14:58:59 +0200
	Receive transid: 	0
	Receive time: 		-
	Snapshot(s):
				snapshots/Wurzel.20260828T150000+0200
				snapshots/Wurzel.20260828T160000+0200
	Quota group:		n/a`,
			want: &SubvolumeInfo{
				RootLine:       "Wurzel",
				Name:           "Wurzel",
				UUID:           "6840cf16-56a9-e949-8c84-8dc5d50981c6",
				ParentUUID:     "-",
				ReceivedUUID:   "-",
				SubvolumeID:    256,
				Generation:     212034270,
				GenAtCreation:  6,
				ParentID:       5,
				TopLevelID:     5,
				Flags:          "-",
				SendTransID:    0,
				ReceiveTransID: 0,
				Snapshots: []string{
					"snapshots/Wurzel.20260828T150000+0200",
					"snapshots/Wurzel.20260828T160000+0200",
				},
				QuotaGroup: "n/a",
			},
		},
		{
			name: "archived subvolume",
			in: `ServerArchiv/Wurzel.20260726T000000+0200
	Name: 			Wurzel.20260726T000000+0200
	UUID: 			0869902a-fdda-424c-9e9a-384422b0a13e
	Parent UUID: 		987fbb21-e5a9-0143-9966-8764997fada1
	Received UUID: 		95f1c440-2e11-114c-89d7-e1d4ca9952b9
	Creation time: 		2026-07-26 00:06:25 +0200
	Subvolume ID: 		221274
	Generation: 		870244
	Gen at creation: 	828239
	Parent ID: 		256
	Top level ID: 		256
	Flags: 			readonly
	Send transid: 		211842439
	Send time: 		2026-07-26 00:06:25 +0200
	Receive transid: 	828240
	Receive time: 		2026-07-26 00:06:39 +0200
	Snapshot(s):
	Quota group:		n/a`,
			want: &SubvolumeInfo{
				RootLine:       "ServerArchiv/Wurzel.20260726T000000+0200",
				Name:           "Wurzel.20260726T000000+0200",
				UUID:           "0869902a-fdda-424c-9e9a-384422b0a13e",
				ParentUUID:     "987fbb21-e5a9-0143-9966-8764997fada1",
				ReceivedUUID:   "95f1c440-2e11-114c-89d7-e1d4ca9952b9",
				SubvolumeID:    221274,
				Generation:     870244,
				GenAtCreation:  828239,
				ParentID:       256,
				TopLevelID:     256,
				Flags:          "readonly",
				SendTransID:    211842439,
				ReceiveTransID: 828240,
				QuotaGroup:     "n/a",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseBtrfsSubvolumeShow(tt.in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got.RootLine != tt.want.RootLine ||
				got.Name != tt.want.Name ||
				got.UUID != tt.want.UUID ||
				got.ParentUUID != tt.want.ParentUUID ||
				got.ReceivedUUID != tt.want.ReceivedUUID ||
				got.SubvolumeID != tt.want.SubvolumeID ||
				got.Generation != tt.want.Generation ||
				got.GenAtCreation != tt.want.GenAtCreation ||
				got.ParentID != tt.want.ParentID ||
				got.TopLevelID != tt.want.TopLevelID ||
				got.Flags != tt.want.Flags ||
				got.SendTransID != tt.want.SendTransID ||
				got.ReceiveTransID != tt.want.ReceiveTransID ||
				got.QuotaGroup != tt.want.QuotaGroup ||
				!reflect.DeepEqual(got.Snapshots, tt.want.Snapshots) {
				t.Fatalf("unexpected result:\n got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}
