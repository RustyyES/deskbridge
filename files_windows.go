//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

var (
	curFilePeer atomic.Pointer[peer]
	fileOut     fileSender
	recvJanitor receivedJanitor
)

func receivedDir() string { return filepath.Join(appDir, "received") }

func freeSpace(dir string) (uint64, bool) {
	var avail uint64
	if err := windows.GetDiskFreeSpaceEx(u16p(dir), &avail, nil, nil); err != nil {
		return 0, false
	}
	return avail, true
}

func notifyFiles(msg string, popup bool) {
	logf("%s", msg)
	if popup {
		trayNotify(msg)
	}
}

// fileLink reads the file channel: transfers from the PC, and pings.
func fileLink(fl *peer, done chan struct{}, errc chan error) {
	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if err := fl.send(mPing, nil); err != nil {
					errc <- err
					return
				}
			}
		}
	}()
	recv := &fileReceiver{base: receivedDir(), free: freeSpace}
	defer recv.reset(true)
	var genAtBegin uint64
	for {
		t, p, err := readFrame(fl.c, deadAfter, maxFrame)
		if err != nil {
			errc <- fmt.Errorf("file link: %w", err)
			return
		}
		switch t {
		case mFilesReject:
			fileOut.cancel()
		case mFilesBegin, mFileData, mFilesEnd, mFilesAbort:
			if t == mFilesBegin {
				genAtBegin = localClipGen.Load()
			}
			roots, err := recv.handle(t, p)
			switch {
			case err != nil:
				fl.send(mFilesReject, nil)
				notifyFiles("Files from the PC not received: "+err.Error(), true)
			case t == mFilesBegin && recv.hdr != nil:
				notifyFiles("Receiving "+recv.hdr.describe()+" from the PC", recv.hdr.Total >= notifyAbove)
			case roots != nil && localClipGen.Load() != genAtBegin:
				notifyFiles("Files from the PC are in "+filepath.Dir(roots[0])+" (the clipboard changed while they arrived)", true)
			case roots != nil:
				if cfg.Load().Paused {
					break
				}
				deliverFiles(roots)
				recvJanitor.delivered(roots)
				notifyFiles("Files from the PC are ready to paste", false)
			}
		}
	}
}
