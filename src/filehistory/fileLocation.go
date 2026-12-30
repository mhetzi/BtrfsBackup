package filehistory

import (
	"fmt"
	"regexp"
	"strings"
)

type FileLocationType uint8

const (
	INVALID_LOCATION  FileLocationType = 0
	SNAPSHOT_LOCATION FileLocationType = 1
	TARGET_LOCATION   FileLocationType = 2
)

var uriRegex = regexp.MustCompile("/^(.*?):/+(.*?)//(.*?)$/gm")

func SplitPathUri(uri string) (location FileLocationType, target string, path string) {
	location, target, path = INVALID_LOCATION, "", ""

	haveMatches := uriRegex.MatchString(uri)
	if !haveMatches {
		return
	}

	matches := uriRegex.FindAllString(uri, -1)
	switch matches[0] {
	case "target":
		location = TARGET_LOCATION
		target = matches[1]
		path = matches[2]
	case "snap":
		location = SNAPSHOT_LOCATION
		path = matches[2]
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return
}

func GetPathUri(IsSnap bool, ParentPath, Path, TargetName string) string {
	if IsSnap {
		return fmt.Sprintf("snap://%s%s", ParentPath, Path)
	}
	return fmt.Sprintf("target://%s/%s%s", TargetName, ParentPath, Path)
}
