"""Check SwiftUI copy and the Neon handoff without a simulator or a recorder."""
import json
from pathlib import Path
import plistlib
import re
import unittest

ROOT = Path(__file__).resolve().parent
CATALOG = json.loads((ROOT / 'Shared/Localizable.xcstrings').read_text())['strings']
PERMISSIONS = json.loads((ROOT / 'App/InfoPlist.xcstrings').read_text())['strings']
CALL = re.compile(
    r'\b(?:Text|Label|Button|Menu|Section|Tab|Toggle|Picker|DatePicker|TextField|SecureField|'
    r'NavigationLink|LabeledContent|DisclosureGroup|ContentUnavailableView|ProgressView|'
    r'Stepper|Link|GroupBox|alert|confirmationDialog|navigationTitle|accessibilityLabel|'
    r'accessibilityHint|accessibilityValue|help)\s*\(\s*(?:verbatim:\s*)?#*"'
)


class CopyTests(unittest.TestCase):
    def test_no_literal_view_copy(self):
        for folder in ('App', 'Notification'):
            for file in (ROOT / folder).rglob('*.swift'):
                source = file.read_text()
                for match in CALL.finditer(source):
                    self.fail(f'{file.name} line {source.count(chr(10), 0, match.start()) + 1}: use a catalog key')
                self.assertNotRegex(source, r'\.(?:title|body|subtitle)\s*=\s*"')
                self.assertNotRegex(source, r'\b(?:NSLocalizedString\(|String\(localized:)')
        for example in ['Text("bad")', 'Button(\n "bad")', 'Text(verbatim: "bad")', '.accessibilityLabel("bad")']:
            self.assertRegex(example, CALL)

    def test_app_permission_fallbacks_match_english(self):
        app = plistlib.loads((ROOT / 'Config/App.plist').read_bytes())
        for key in ('NSCameraUsageDescription', 'NSLocalNetworkUsageDescription',
                    'NSLocationWhenInUseUsageDescription', 'NSLocationAlwaysAndWhenInUseUsageDescription'):
            self.assertEqual(app[key], PERMISSIONS[key]['localizations']['en']['stringUnit']['value'], key)

    def test_catalog_and_handoff(self):
        guide = (ROOT / 'COPY.md').read_text()
        accessors = (ROOT / 'Shared/Copy.swift').read_text()
        self.assertEqual(set(re.findall(r'String\(localized:\s*"([^"]+)"', accessors)),
                         {key for key in CATALOG if key.startswith('jiris.')})
        rows = re.findall(r'^\| `([^`]+)` \|', guide, re.MULTILINE)
        self.assertCountEqual(rows, (CATALOG | PERMISSIONS).keys())
        pending = guide.split('## Needs Neon\n')[1].split('## Translated\n')[0]
        pending_keys = set(re.findall(r'^\| `([^`]+)` \|', pending, re.MULTILINE))
        app = '\n'.join(file.read_text() for folder in ('App', 'Notification', 'Shared')
                        for file in (ROOT / folder).rglob('*.swift') if file.name != 'Copy.swift')
        self.assertNotRegex(app, r'requestRecordPermission|\.playAndRecord|audioTrack\(withTrackId:')
        for key, entry in (CATALOG | PERMISSIONS).items():
            unit = entry['localizations']['en']['stringUnit']
            self.assertEqual(unit['state'], 'needs_review' if key in pending_keys else 'translated', key)
            if key.startswith('jiris.'):
                self.assertRegex(app, r'\bL\.' + re.escape(key[6:]) + r'\b', key)
            self.assertIn(f'`{key}`', guide)
            self.assertRegex(entry['comment'], r'Maximum \d+')
            self.assertTrue(entry['localizations']['en']['stringUnit']['value'].strip(), key)
        for permission in ('Camera', 'PhotoLibraryAdd', 'LocalNetwork'):
            self.assertIn(f'NS{permission}UsageDescription', PERMISSIONS)
        for label in 'person car truck bus bicycle motorcycle dog cat bird horse sheep cow bear package motion other'.split():
            self.assertIn(f'box.{label}', CATALOG)
            self.assertIn(f'push.{label}.title', CATALOG)
            self.assertEqual(CATALOG[f'push.{label}.body']['localizations']['en']['stringUnit']['value'], '%@')
        accessibility = CATALOG['box.accessibility']['localizations']['en']['stringUnit']['value']
        self.assertCountEqual(re.findall(r'%\d\$@', accessibility), ['%1$@', '%2$@'])
        for problem in ('camera_offline', 'disk', 'archive'):
            self.assertIn('push.' + problem + '.title', CATALOG)
            self.assertIn('push.' + problem + '.body', CATALOG)
            self.assertIn('push.' + problem, CATALOG)


if __name__ == '__main__':
    unittest.main()
