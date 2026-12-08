"""Tests for the review fixes in the bundled tools (run: python3 -m unittest tools/test_review_fixes.py)."""
import importlib.util, os, unittest

HERE = os.path.dirname(os.path.abspath(__file__))


def load(name, rel):
    spec = importlib.util.spec_from_file_location(name, os.path.join(HERE, rel))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class WebScrape(unittest.TestCase):
    def test_a_redirect_to_a_private_address_is_refused(self):
        ws = load("web_scrape_run", "web-scrape/run.py")
        h = ws._CheckedRedirect()
        for target in ("http://127.0.0.1:8080/jobs", "http://169.254.169.254/latest/meta-data", "file:///etc/passwd"):
            with self.assertRaises(ws.SsrfRefusedError, msg=target):
                h.redirect_request(None, None, 302, "Found", {}, target)


class SystemInfo(unittest.TestCase):
    def test_commands_that_run_other_commands_are_not_allowed(self):
        si = load("system_info_run", "system-info/run.py")
        for cmd in ("find / -exec id {} +", "awk 'BEGIN{system(\"id\")}'", "sed -n 'e id' /etc/hostname"):
            self.assertFalse(si._is_allowed(cmd)[0], cmd)
        self.assertTrue(si._is_allowed("uptime")[0])


if __name__ == "__main__":
    unittest.main()
