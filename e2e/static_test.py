# SPDX-License-Identifier: MIT
"""Checks of the built zips, the embedded page, the CI workflow and the README."""
import io, os, re, struct, subprocess, unittest, zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def git(*args):
    return subprocess.run(["git", *args], cwd=ROOT, check=True, capture_output=True, text=True).stdout


class Zips(unittest.TestCase):
    def test_each_zip_holds_one_gui_exe_readme_and_license(self):
        for arch, machine in (("amd64", 0x8664), ("arm64", 0xAA64)):
            with zipfile.ZipFile(ROOT / "build" / f"LANShare-windows-{arch}.zip") as z:
                self.assertEqual(sorted(z.namelist()), ["LANShare.exe", "LICENSE", "README.md"])
                exe = z.read("LANShare.exe")
            pe = struct.unpack_from("<I", exe, 0x3C)[0]
            self.assertEqual(exe[pe:pe + 4], b"PE\0\0")
            self.assertEqual(struct.unpack_from("<H", exe, pe + 4)[0], machine)
            self.assertEqual(struct.unpack_from("<H", exe, pe + 24 + 68)[0], 2, "not the GUI subsystem")
            self.assertIn(b"CGO_ENABLED=0", exe)


class Page(unittest.TestCase):
    def test_web_is_shared_and_not_copied(self):
        # One page for both apps, so it must not name either OS.
        page = (ROOT / "web/index.html").read_text()
        for word in ("Mac", "Windows", "menu bar", "tray"):
            self.assertNotIn(word, page)
        files = git("ls-files", "-co", "--exclude-standard").splitlines()
        for name in ("app.js", "lib.js", "mp4.js", "style.css", "index.html"):
            self.assertEqual([f for f in files if os.path.basename(f) == name], ["web/" + name])


def jobs():
    text = (ROOT / ".github/workflows/macos.yml").read_text()
    body = text.split("\njobs:\n", 1)[1]
    parts = re.split(r"^  ([\w-]+):\n", body, flags=re.M)
    return dict(zip(parts[1::2], parts[2::2]))


class Workflow(unittest.TestCase):
    def test_ubuntu_job(self):
        j = jobs()["windows-build"]
        for part in ("runs-on: ubuntu-latest", "gofmt -l", "exit 1", "go vet ./...", "GOOS=windows GOARCH=amd64 go vet",
                     "GOOS=windows GOARCH=arm64 go vet", "go test ./...", "scripts/build-windows.sh",
                     "upload-artifact", "build/LANShare-windows-*.zip"):
            self.assertIn(part, j)

    def test_windows_job(self):
        j = jobs()["windows-test"]
        for part in ("runs-on: windows-latest", "go test ./...", "Start-Process", "/api/status", "StatusCode -ne 200"):
            self.assertIn(part, j)
        self.assertNotIn("continue-on-error", j)

    def test_release_job(self):
        j = jobs()["release"]
        self.assertIn("startsWith(github.ref, 'refs/tags/v')", j)
        needs = re.search(r"needs: \[(.*)\]", j).group(1).split(", ")
        self.assertTrue({"windows-build", "windows-test"} <= set(needs), needs)
        self.assertTrue(set(needs) <= set(jobs()), needs)
        for name in ("LANShare.zip", "LANShare-windows-amd64.zip", "LANShare-windows-arm64.zip"):
            self.assertIn(name, j.split("gh release create", 1)[1])


class Readme(unittest.TestCase):
    def test_smartscreen_and_network_profile(self):
        text = (ROOT / "README.md").read_text()
        for part in ("More info → Run anyway", "Private network", "**Public**", "Windows Firewall"):
            self.assertIn(part, text)


if __name__ == "__main__":
    unittest.main()
