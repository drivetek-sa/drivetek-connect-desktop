package drop

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// freeSpace is how many bytes this user can still write in dir's volume.
func freeSpace(dir string) (uint64, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var avail uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, nil, nil); err != nil {
		return 0, err
	}
	return avail, nil
}

// markFromInternet gives a file the Mark of the Web, a Zone.Identifier stream
// in the Internet zone, so SmartScreen and Office's Protected View treat a
// received file like a download. The stream belongs to the file, so it stays
// through the hard link or rename into Downloads. Volumes without alternate
// data streams (FAT, exFAT) fail; the caller only logs that.
func markFromInternet(path, hostURL string) error {
	data := "[ZoneTransfer]\r\nZoneId=3\r\n"
	if u := strings.NewReplacer("\r", "", "\n", "").Replace(hostURL); u != "" {
		data += "HostUrl=" + u + "\r\n"
	}
	return os.WriteFile(path+":Zone.Identifier", []byte(data), 0o644)
}
