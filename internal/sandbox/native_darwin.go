package sandbox

import "path/filepath"

const launcherPath = "/usr/bin/sandbox-exec"

// Pass fixture paths as Seatbelt parameters, never as profile source.
const offline = `(version 1)
(deny default)
(allow process-exec process-fork)
(allow signal (target self) (target children))
(allow sysctl-read)
(allow file-read* file-map-executable
    (subpath "/bin") (subpath "/usr/bin") (subpath "/usr/lib")
    (subpath "/System/Library") (subpath "/System/Volumes/Preboot/Cryptexes"))
(allow file-read* (literal "/") (subpath (param "INPUT")))
(allow file-read* file-write*
    (literal "/dev/null") (subpath (param "HOME")) (subpath (param "TMP"))
    (subpath (param "WORK")))`

func platformArgs(root string) []string {
	return []string{
		"-D", "INPUT=" + filepath.Join(root, "input"),
		"-D", "HOME=" + filepath.Join(root, "home"),
		"-D", "TMP=" + filepath.Join(root, "tmp"),
		"-D", "WORK=" + filepath.Join(root, "work"),
		"-p", offline,
	}
}
