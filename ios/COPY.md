# iOS copy handoff

The existing English entries are from Neon. A new key gets a placeholder, and a line in the section below until Neon has written it. Limits are characters. Preserve format arguments and stable keys. Permission keys belong in the InfoPlist catalog. All other keys belong in Localizable. Camera names and recorder data come from the API.

## Needs Neon

| Key | Screen and place | Facts or intent | Max | Arguments |
|---|---|---|---:|---|

## Translated

| Key | Screen and place | Facts or intent | Max | Arguments |
|---|---|---|---:|---|
| `jiris.display` | Recorder, Display | Display | 30 | — |
| `jiris.displayWake` | Recorder, Display | Wake on activity | 30 | — |
| `jiris.displayAlways` | Recorder, Display | Always on | 30 | — |
| `jiris.displayOffNote` | Recorder, Display | Shows only the login prompt. | 60 | — |
| `jiris.displayWakeNote` | Recorder, Display | Sleeps after 10 minutes. Wakes on a key press or when a person, car, or animal is detected. | 120 | — |
| `jiris.displayAlwaysNote` | Recorder, Display | Stays on continuously. | 60 | — |
| `jiris.displayNote` | Recorder, Display | Shows live camera video on a monitor plugged into the recorder PC. View-only, with no settings or recordings. Press Esc on the PC keyboard to return to the login prompt. | 200 | — |
| `jiris.notifications` | Notifications | Notifications | 30 | — |
| `jiris.notificationsThisPhone` | Notifications | Notifications on this phone | 35 | — |
| `jiris.quietWhenHome` | Notifications | Quiet when someone is home | 35 | — |
| `jiris.quietWhenHomeNote` | Notifications | Daytime camera alerts arrive quietly in Notification Center while anyone is home. Night and away alerts still sound and vibrate. No events are missed. | 180 | — |
| `jiris.nightLoud` | Notifications | Loud at night | 30 | — |
| `jiris.from` | Notifications | From | 15 | — |
| `jiris.to` | Notifications | To | 15 | — |
| `jiris.mutedCameras` | Notifications | Muted cameras | 30 | — |
| `jiris.mutedUntil` | Notifications | Muted until %@ | 40 | %@ time |
| `jiris.unmute` | Notifications | Unmute | 20 | — |
| `jiris.muteCamera30Min` | Notifications | Mute this camera for 30 min | 32 | — |
| `jiris.muteCamera2Hours` | Notifications | Mute this camera for 2 hours | 32 | — |
| `jiris.muteFailedTitle` | Notifications | Camera alerts | 30 | — |
| `jiris.muteFailedBody` | Notifications | Couldn’t mute this camera. Alerts are still on. | 80 | — |
| `jiris.locationAlwaysNote` | Notifications | Alerts still quiet on home Wi-Fi. Set Location to Always in iPhone Settings so this phone updates when you leave or return. | 160 | — |
| `jiris.openSettings` | Notifications | Open Settings | 30 | — |
| `jiris.locationPreciseNote` | Notifications | Alerts still quiet on home Wi-Fi. Approximate location can’t reliably tell when you leave or return. Turn on Precise Location in iPhone Settings. | 180 | — |
| `jiris.homeLocationFinishNote` | Notifications | Open this screen at home on Wi-Fi to finish saving your home location. | 100 | — |
| `jiris.homeLocationPendingNote` | Notifications | Quiet alerts already work on home Wi-Fi. Once an admin saves the home location, this phone also updates when you leave or return. | 160 | — |
| `NSLocationWhenInUseUsageDescription` | Notifications | JIris uses your location to set your home area and check whether you are home so daytime notifications stay quiet. Coordinates stay on your recorder and family phones. Nothing is sent to a cloud. | 200 | — |
| `NSLocationAlwaysAndWhenInUseUsageDescription` | Notifications | JIris uses location in the background only to notice when you leave or return home. Daytime notifications stay quiet while someone is home, but sound and vibrate when everyone is away. | 200 | — |
| `jiris.fullScreen` | Single camera viewer | Full screen | 30 | — |
| `jiris.exitFullScreen` | Single camera viewer | Exit full screen | 30 | — |
| `jiris.otherCameras` | Single camera viewer | Other cameras | 30 | — |
| `jiris.cameraEvents` | Single camera viewer | Recent events | 30 | — |
| `jiris.allEvents` | Single camera viewer | See all | 30 | — |
| `jiris.showInTimeline` | Event viewer | Show in Timeline | 30 | — |
| `jiris.sameDay` | Event viewer | More from the same day | 30 | — |
| `jiris.previousEvent` | Recordings transport, VoiceOver | Jump to the previous event | 30 | — |
| `jiris.connectTitle` | Sign-in and account | Connect to this recorder? | 30 | — |
| `jiris.connectMessage` | Sign-in and account | This link goes to %@. Continue only if you expected it from the person who runs the cameras. A stranger could send a link like this to steal your password. | 200 | %@ host |
| `jiris.connect` | Sign-in and account | Connect | 30 | — |
| `jiris.passwordFor` | Sign-in and account | This password is for %@ | 30 | %@ host |
| `jiris.tokenPassword` | Users and tokens | Your JIris password | 30 | — |
| `jiris.tokenPasswordNote` | Users and tokens | An agent token can control the recorder and never expires, so JIris asks for your password. It works only at home or over Tailscale. | 200 | — |
| `jiris.tokenDetail` | Users and tokens | %1$@, since %2$@ | 30 | %1$@ username and %2$@ date |
| `jiris.phoneKind` | Users and tokens | Phone | 30 | — |
| `jiris.agentKind` | Users and tokens | Agent | 30 | — |
| `jiris.signOutUser` | Users and tokens | Sign out everywhere | 30 | — |
| `jiris.signOutUserTitle` | Users and tokens | Sign %@ out everywhere? | 30 | %@ username |
| `jiris.signOutUserMessage` | Users and tokens | Use this if a phone is lost. All their phones and agent tokens stop working, open invitations are canceled, and their password is removed. Send a new invitation so they can sign in again. | 200 | — |
| `jiris.signOutLater` | Sign-in and account | You are signed out on this phone. JIris will tell the recorder as soon as it is reachable. | 100 | — |
| `jiris.useInvitation` | Sign-in and account | An admin can send you an invitation to sign in without a password. | 100 | — |
| `jiris.basicLogin` | Camera connection | Allow Basic login | 30 | — |
| `jiris.basicLoginNote` | Camera connection | Sends the password in readable text. Turn on only for an old camera that cannot sign in another way, and only when no strangers use the network. | 200 | — |
| `box.accessibility` | Event and notification picture | VoiceOver description of a highlighted object in an event picture | 120 | One %1$@ object label and one %2$@ camera name |
| `box.bear` | Event and notification picture | Name of the highlighted bear | 16 | — |
| `box.bicycle` | Event and notification picture | Name of the highlighted bicycle | 16 | — |
| `box.bird` | Event and notification picture | Name of the highlighted bird | 16 | — |
| `box.bus` | Event and notification picture | Name of the highlighted bus | 16 | — |
| `box.car` | Event and notification picture | Name of the highlighted car | 16 | — |
| `box.cat` | Event and notification picture | Name of the highlighted cat | 16 | — |
| `box.cow` | Event and notification picture | Name of the highlighted cow | 16 | — |
| `box.dog` | Event and notification picture | Name of the highlighted dog | 16 | — |
| `box.horse` | Event and notification picture | Name of the highlighted horse | 16 | — |
| `box.motion` | Event and notification picture | Name of the highlighted motion | 16 | — |
| `box.motorcycle` | Event and notification picture | Name of the highlighted motorcycle | 16 | — |
| `box.other` | Event and notification picture | Name of the highlighted unrecognized object | 16 | — |
| `box.package` | Event and notification picture | Name of the highlighted package | 16 | — |
| `box.person` | Event and notification picture | Name of the highlighted person | 16 | — |
| `box.sheep` | Event and notification picture | Name of the highlighted sheep | 16 | — |
| `box.truck` | Event and notification picture | Name of the highlighted truck | 16 | — |
| `NSCameraUsageDescription` | iOS permission dialog | Scan your invitation code | 90 | — |
| `NSLocalNetworkUsageDescription` | iOS permission dialog | Connect to your recorder | 90 | — |
| `NSPhotoLibraryAddUsageDescription` | iOS permission dialog | Save video clips and pictures | 90 | — |
| `jiris.account` | Sign-in and account, Live wall and camera | Account | 30 | — |
| `jiris.action` | Rules, detection and profiles | Action | 30 | — |
| `jiris.actions` | Rules, detection and profiles | Actions | 30 | — |
| `jiris.activateProfile` | Change history operation | Activate profile | 30 | — |
| `jiris.active` | API status or error | Active | 30 | — |
| `jiris.activity` | Rules, detection and profiles, Event list and clip, API status or error | Activity | 30 | — |
| `jiris.add` | Users and tokens, Rules, detection and profiles, Camera setup | Add | 30 | — |
| `jiris.addCamera` | Camera setup | Add camera | 30 | — |
| `jiris.admin` | User and token role | Admin | 30 | — |
| `jiris.after` | Camera setup | Seconds recorded after event | 30 | — |
| `jiris.agentToken` | Users and tokens | Agent token | 30 | — |
| `jiris.alertFallback` | Unknown notification body | General alert for an unknown event label | 60 | No arguments |
| `jiris.all` | Users and tokens, Rules, detection and profiles, Event list and clip | All | 30 | — |
| `jiris.archive` | System health disk row | Network archive storage on a NAS | 30 | — |
| `jiris.archiveProblem` | System health problem | Archive unavailable or sign-in failed. Recordings stay on the recorder until recovery | 110 | — |
| `jiris.area` | Camera setup | Choose a motion mask or a zone | 30 | — |
| `jiris.audio` | Camera setup | Audio | 30 | — |
| `jiris.automatic` | Recorder settings | Automatic | 30 | — |
| `jiris.available` | Health, updates and history | Available | 30 | — |
| `jiris.badStream` | Timeline and export, API status or error | Video unavailable | 30 | — |
| `jiris.bear` | Event label and filters | Bear | 30 | — |
| `jiris.before` | Camera setup | Seconds recorded before event | 30 | — |
| `jiris.bicycle` | Event label and filters | Bicycle | 30 | — |
| `jiris.bird` | Event label and filters | Bird | 30 | — |
| `jiris.brand` | Sign-in and account | JIris | 30 | — |
| `jiris.bus` | Event label and filters | Bus | 30 | — |
| `jiris.camera` | Rules, detection and profiles, Camera setup, Event list and clip | Camera | 30 | — |
| `jiris.cameraAddress` | Camera setup | Camera address | 30 | — |
| `jiris.cameraLogin` | API status or error | Check the camera login | 64 | — |
| `jiris.cameraOffline` | System problem | Camera offline | 40 | No arguments |
| `jiris.cameras` | Users and tokens, Recorder menu, Camera setup, Timeline and export | Cameras | 30 | — |
| `jiris.cannotUndo` | Error alert | This change cannot be undone | 64 | — |
| `jiris.capacity` | Health, updates and history | Capacity (GB) | 30 | — |
| `jiris.car` | Event label and filters | Car | 30 | — |
| `jiris.cat` | Event label and filters | Cat | 30 | — |
| `jiris.check` | Health, updates and history | Check | 30 | — |
| `jiris.checking` | API status or error | Checking | 30 | — |
| `jiris.close` | Live wall and camera | Close | 30 | — |
| `jiris.conflict` | API status or error | This has changed. Refresh first | 64 | — |
| `jiris.connected` | Camera setup | Connected | 30 | — |
| `jiris.connecting` | Live wall and camera, API status or error | Connecting | 30 | — |
| `jiris.connection` | Camera setup | Connection | 30 | — |
| `jiris.continuous` | API status or error | Continuous | 30 | — |
| `jiris.cooldown` | Rules, detection and profiles | Cooldown in seconds | 30 | — |
| `jiris.coralpcie` | API status or error | Coral PCIe | 30 | — |
| `jiris.coralusb` | API status or error | Coral USB | 30 | — |
| `jiris.cow` | Event label and filters | Cow | 30 | — |
| `jiris.cpu` | Health, updates and history, API status or error | CPU | 30 | — |
| `jiris.create` | Users and tokens | Create | 30 | — |
| `jiris.createAlertRule` | Change history operation | Create alert rule | 30 | — |
| `jiris.createCamera` | Change history operation | Create camera | 30 | — |
| `jiris.createProfile` | Change history operation | Create profile | 30 | — |
| `jiris.createToken` | Change history operation | Create token | 30 | — |
| `jiris.createUser` | Change history operation | Create user | 30 | — |
| `jiris.credentials` | API status or error | Check your login or code | 64 | — |
| `jiris.current` | Sign-in and account | Current password | 30 | — |
| `jiris.day` | Timeline and export | 1 day | 30 | — |
| `jiris.days` | Health, updates and history | How many days of recordings the disk holds | 30 | — |
| `jiris.deleteAlertRule` | Change history operation | Delete alert rule | 30 | — |
| `jiris.deleteCamera` | Change history operation | Delete camera | 30 | — |
| `jiris.deleteEvent` | Event detail | Confirm removal of this event | 30 | No arguments |
| `jiris.deleteProfile` | Change history operation | Delete profile | 30 | — |
| `jiris.deleteToken` | Change history operation | Delete token | 30 | — |
| `jiris.deleteUser` | Change history operation | Delete user | 30 | — |
| `jiris.detection` | Recorder menu, Rules, detection and profiles, Camera setup | Detection | 30 | — |
| `jiris.devices` | Users and tokens | Devices | 30 | — |
| `jiris.disabled` | API status or error | Disabled | 30 | — |
| `jiris.discover` | Camera setup | Discover | 30 | — |
| `jiris.diskProblem` | System problem | Recording disk problem | 40 | No arguments |
| `jiris.disks` | Health, updates and history | Disks | 30 | — |
| `jiris.dog` | Event label and filters | Dog | 30 | — |
| `jiris.done` | Users and tokens, Event list and clip, Timeline and export, Live wall and camera | Done | 30 | — |
| `jiris.drawHint` | Camera setup | Tap three or more corners on the snapshot, add shape, then save camera | 120 | — |
| `jiris.edit` | Rules, detection and profiles | Edit | 30 | — |
| `jiris.email` | API status or error | Email | 30 | — |
| `jiris.emailHost` | Recorder settings | Mail server | 30 | — |
| `jiris.enable` | Recorder settings | Enable | 30 | — |
| `jiris.enableMQTT` | Recorder settings | MQTT delivery | 30 | — |
| `jiris.enableMail` | Recorder settings | Email delivery | 30 | — |
| `jiris.enabled` | Rules, detection and profiles, Camera setup | Enabled | 30 | — |
| `jiris.end` | Rules, detection and profiles, Timeline and export | End | 30 | — |
| `jiris.eventNote` | Event detail | Optional note on this event, editable by viewers | 30 | No arguments |
| `jiris.events` | Event list and clip, Sign-in and account, Timeline and export, API status or error | Events | 14 | — |
| `jiris.expired` | Session alerts | Sign in again | 30 | — |
| `jiris.export` | Event list and clip, Timeline and export | Export | 30 | — |
| `jiris.exportsFull` | Export alert | Exports reached their storage budget. Delete old exports before trying again | 90 | — |
| `jiris.failed` | API status or error | Couldn’t complete this request | 64 | — |
| `jiris.featured` | Live wall and camera | Featured | 30 | — |
| `jiris.filters` | Event list and clip | Filters | 30 | — |
| `jiris.forbidden` | API status or error | You don’t have access | 64 | — |
| `jiris.fri` | Profile weekday button | Fri | 5 | — |
| `jiris.goNow` | Recordings toolbar | Return to the latest time window | 30 | — |
| `jiris.grid` | Live wall and camera | Grid | 30 | — |
| `jiris.hardware` | Rules, detection and profiles | Hardware | 30 | — |
| `jiris.health` | Recorder menu, Health, updates and history | System health | 30 | — |
| `jiris.history` | Recorder menu, Health, updates and history | Who changed settings, including agents, and undo | 30 | — |
| `jiris.horse` | Event label and filters | Horse | 30 | — |
| `jiris.hour` | Timeline and export | 1 hour | 30 | — |
| `jiris.idle` | API status or error | Idle | 30 | — |
| `jiris.install` | Health, updates and history, API status or error | Install | 30 | — |
| `jiris.installing` | API status or error | Installing | 30 | — |
| `jiris.invalid` | API status or error | Check the values and try again | 64 | — |
| `jiris.invalidLink` | Sign-in and account, Session alerts | Check the invitation link | 64 | — |
| `jiris.invitation` | Sign-in and account | Invitation link | 30 | — |
| `jiris.invite` | Users and tokens | Make a single-use invitation valid for seven days | 30 | — |
| `jiris.inviteHint` | Sign-in and account | Open the invitation you received or scan its QR code | 120 | — |
| `jiris.large` | Live wall and camera | Large | 30 | — |
| `jiris.lastAdmin` | Error alert | Keep at least one administrator | 64 | — |
| `jiris.layout` | Live wall and camera | Change wall tile size and camera order | 30 | — |
| `jiris.limit` | API status or error | Try again later | 30 | — |
| `jiris.listen` | Live wall and camera | Listen | 30 | — |
| `jiris.live` | Sign-in and account, Live wall and camera | Tab and VoiceOver status for a feed receiving fresh video frames | 14 | — |
| `jiris.mainStream` | Camera setup | Main stream | 30 | — |
| `jiris.markNew` | Event list and clip | Mark unreviewed | 30 | — |
| `jiris.mask` | Camera setup | Area ignored by motion detection | 30 | — |
| `jiris.masks` | Camera setup | Masks | 30 | — |
| `jiris.memory` | Health, updates and history | Memory | 30 | — |
| `jiris.minimum` | Sign-in and account | At least 10 characters for a new password | 64 | — |
| `jiris.minimumScore` | Rules, detection and profiles, Camera setup | Minimum score | 30 | — |
| `jiris.missingItem` | Error alert | This item no longer exists | 64 | — |
| `jiris.mode` | Camera setup | Mode | 30 | — |
| `jiris.model` | Rules, detection and profiles | Model | 30 | — |
| `jiris.mon` | Profile weekday button | Mon | 5 | — |
| `jiris.more` | Event list and clip, Health, updates and history, Recorder menu | More | 30 | — |
| `jiris.motion` | Camera setup, API status or error | Motion without an object classification | 30 | — |
| `jiris.motorcycle` | Event label and filters | Motorcycle | 30 | — |
| `jiris.mqtt` | API status or error | MQTT | 30 | — |
| `jiris.mqttAddress` | Recorder settings | Broker URL | 30 | — |
| `jiris.mute` | Live wall and camera | Mute | 30 | — |
| `jiris.name` | Users and tokens, Rules, detection and profiles, Camera setup | Name | 30 | — |
| `jiris.network` | Session alerts | Couldn’t reach the recorder | 64 | — |
| `jiris.newPassword` | Sign-in and account | New password | 30 | — |
| `jiris.nextEvent` | Timeline and export | Next event | 30 | — |
| `jiris.noCameras` | Live wall and camera | No cameras | 30 | — |
| `jiris.noDetector` | System problem | No working detector | 40 | No arguments |
| `jiris.noEvents` | Event list and clip | No events | 30 | — |
| `jiris.noRecording` | Error alert | No recording at this time | 64 | — |
| `jiris.noRoute` | API status or error | Camera unreachable | 30 | — |
| `jiris.notLive` | Live wall and camera | Warning replacing a stale or offline picture, no live frames arriving | 14 | — |
| `jiris.notes` | Health, updates and history | Notes | 30 | — |
| `jiris.notificationsOff` | Sign-in and account | Allow notifications in Settings | 64 | — |
| `jiris.notify` | Recorder settings | Notify only | 30 | — |
| `jiris.nvidia` | API status or error | NVIDIA | 30 | — |
| `jiris.off` | API status or error | Off | 30 | — |
| `jiris.offline` | Sign-in and account, API status or error | Recorder or camera connection lost | 30 | — |
| `jiris.ok` | Sign-in and account | OK | 30 | — |
| `jiris.once` | Users and tokens | The new agent secret is visible only now | 120 | — |
| `jiris.online` | API status or error | Online | 30 | — |
| `jiris.openvinoGPU` | Detector priority | Intel GPU via OpenVINO | 30 | No arguments |
| `jiris.openvinoNPU` | Detector priority | Intel NPU via OpenVINO | 30 | No arguments |
| `jiris.operatorRole` | User and token role | Operator | 30 | — |
| `jiris.orderCameras` | Change history operation | Order cameras | 30 | — |
| `jiris.other` | Event label | Unrecognized object label | 30 | — |
| `jiris.package` | Event label and filters | Package | 30 | — |
| `jiris.pair` | Sign-in and account | Redeem invitation or installer code | 30 | — |
| `jiris.pairCode` | Sign-in and account | Invitation link or code | 64 | — |
| `jiris.password` | Camera setup, Sign-in and account | Password | 30 | — |
| `jiris.pause` | Timeline and export | Pause | 30 | — |
| `jiris.person` | Event label and filters | Person | 30 | — |
| `jiris.photoAccess` | Error alert | Allow adding to Photos in Settings | 64 | — |
| `jiris.picture` | Rules, detection and profiles | Picture | 30 | — |
| `jiris.pinError` | Error alert | Could not verify this recorder | 64 | — |
| `jiris.pip` | Live wall and camera | Picture in picture | 30 | — |
| `jiris.play` | Timeline and export | Play | 30 | — |
| `jiris.port` | Recorder settings | Port | 30 | — |
| `jiris.prefix` | Recorder settings | Topic prefix | 30 | — |
| `jiris.previousWindow` | Timeline and export | Previous window | 30 | — |
| `jiris.priority` | Rules, detection and profiles | Detector order | 30 | — |
| `jiris.probe` | Camera setup | Probe | 30 | — |
| `jiris.profile` | Rules, detection and profiles | Editor for a scheduled mode such as Home or Away | 30 | — |
| `jiris.profiles` | Recorder menu, Rules, detection and profiles, Live wall and camera | Profiles | 30 | — |
| `jiris.push` | API status or error | Push | 30 | — |
| `jiris.ready` | API status or error | Ready | 30 | — |
| `jiris.recipients` | Rules, detection and profiles | Recipients | 30 | — |
| `jiris.recorded` | Timeline and export | Timeline legend for available recordings | 30 | — |
| `jiris.recorder` | Recorder menu, Sign-in and account, Health, updates and history | Recorder | 14 | — |
| `jiris.recording` | Camera setup | Recording | 30 | — |
| `jiris.regions` | Camera setup | Zones and masks | 30 | — |
| `jiris.remote` | Recorder settings | Remote access | 30 | — |
| `jiris.remoteExplain` | Recorder settings | Remote access uses a Cloudflare tunnel, blank token keeps the configured secret | 120 | — |
| `jiris.remoteHost` | Recorder settings | Public host name | 30 | — |
| `jiris.remoteWarning` | Recorder settings | Ask owner to confirm public HTTPS access through Cloudflare | 120 | — |
| `jiris.remove` | Rules, detection and profiles | Remove | 30 | — |
| `jiris.removeCamera` | Camera setup | Remove camera | 30 | — |
| `jiris.reserve` | Recorder settings | Percentage of disk to leave free | 30 | — |
| `jiris.reset` | Event list and clip | Reset | 30 | — |
| `jiris.restart` | Health, updates and history | The recorder will restart | 64 | — |
| `jiris.retention` | Recorder settings | Default days to keep | 30 | — |
| `jiris.retentionAuto` | Recorder settings | Until space is needed | 64 | — |
| `jiris.review` | Sign-in and account, Timeline and export | Tab for synchronized recorded video | 14 | — |
| `jiris.revoke` | Users and tokens | Revoke | 30 | — |
| `jiris.role` | Users and tokens | Role | 30 | — |
| `jiris.rollback` | Health, updates and history, API status or error | Rollback | 30 | — |
| `jiris.rule` | Rules, detection and profiles | Rule | 30 | — |
| `jiris.rules` | Recorder menu, Rules, detection and profiles | Alert rules | 30 | — |
| `jiris.sat` | Profile weekday button | Sat | 5 | — |
| `jiris.save` | Users and tokens, Rules, detection and profiles, Camera setup, Sign-in and account | Save | 30 | — |
| `jiris.saved` | Rules, detection and profiles, Timeline and export, Live wall and camera | Saved | 30 | — |
| `jiris.scan` | Sign-in and account | Scan QR code | 30 | — |
| `jiris.schedule` | Rules, detection and profiles | Schedule | 30 | — |
| `jiris.scrub` | Timeline and export | Scrub | 30 | — |
| `jiris.sender` | Recorder settings | From address | 30 | — |
| `jiris.sensitivity` | Camera setup | Sensitivity | 30 | — |
| `jiris.settings` | Recorder settings | Admin recorder configuration | 30 | — |
| `jiris.shareInvite` | Users and tokens | Share invite | 30 | — |
| `jiris.sheep` | Event label and filters | Sheep | 30 | — |
| `jiris.signIn` | Sign-in and account | Sign in | 30 | — |
| `jiris.signOut` | Sign-in and account | Sign out | 30 | — |
| `jiris.size` | Live wall and camera | Size | 30 | — |
| `jiris.snapshot` | Live wall and camera | Save a still frame to Photos | 30 | — |
| `jiris.star` | Event list and clip | Keep this event recording from expiring | 30 | — |
| `jiris.starred` | Event list and clip | Starred | 30 | — |
| `jiris.start` | Rules, detection and profiles, Timeline and export | Start | 30 | — |
| `jiris.startUpdate` | Change history operation | Start update | 30 | — |
| `jiris.status` | Health, updates and history | Status | 30 | — |
| `jiris.statusFailed` | Recorder settings | Failed | 30 | — |
| `jiris.storage` | API status or error | Couldn’t save sign-in details | 64 | — |
| `jiris.stun` | Recorder settings | STUN server | 30 | — |
| `jiris.subStream` | Camera setup | Sub stream | 30 | — |
| `jiris.sun` | Profile weekday button | Sun | 5 | — |
| `jiris.temperature` | Health, updates and history | Temperature | 30 | — |
| `jiris.tenMinutes` | Timeline and export | 10 min | 30 | — |
| `jiris.testRule` | Rules, detection and profiles | Test rule | 30 | — |
| `jiris.thu` | Profile weekday button | Thu | 5 | — |
| `jiris.timezone` | Recorder settings | Time zone | 30 | — |
| `jiris.tokens` | Users and tokens, Recorder menu | Phones and tokens | 30 | — |
| `jiris.tooLarge` | Error alert | Request too large | 30 | — |
| `jiris.tooManyExports` | Export error | Wait for running exports before starting another | 64 | No arguments |
| `jiris.tooManyViewers` | Live camera status | Live connection limit reached. Close another stream before retrying | 35 | — |
| `jiris.topic` | Rules, detection and profiles | Topic | 30 | — |
| `jiris.truck` | Event label and filters | Truck | 30 | — |
| `jiris.tue` | Profile weekday button | Tue | 5 | — |
| `jiris.tunnel` | Recorder settings | Cloudflare tunnel token | 64 | — |
| `jiris.undo` | Health, updates and history | Undo | 30 | — |
| `jiris.undoChange` | Change history operation | Undo change | 30 | — |
| `jiris.undoPoint` | Camera setup | Undo point | 30 | — |
| `jiris.unknown` | API status or error | Unknown | 30 | — |
| `jiris.unreviewed` | Event list and clip | Unreviewed | 30 | — |
| `jiris.unstar` | Event list and clip | Remove event recording protection | 30 | — |
| `jiris.updateAlertRule` | Change history operation | Update alert rule | 30 | — |
| `jiris.updateCamera` | Change history operation | Update camera | 30 | — |
| `jiris.updateDetectionSettings` | Change history operation | Update detection settings | 64 | — |
| `jiris.updateFrom` | Recorder settings | First hour of automatic update window (0–23) | 30 | — |
| `jiris.updateProfile` | Change history operation | Update profile | 30 | — |
| `jiris.updateSettings` | Change history operation | Update settings | 30 | — |
| `jiris.updateTo` | Recorder settings | Last hour of automatic update window (0–23) | 30 | — |
| `jiris.updateUser` | Change history operation | Update user | 30 | — |
| `jiris.updates` | Recorder menu, Health, updates and history | Updates | 30 | — |
| `jiris.invitationAction` | Sign-in and account | Use invitation | 30 | — |
| `jiris.used` | Health, updates and history | Used (GB) | 30 | — |
| `jiris.user` | Users and tokens | User | 30 | — |
| `jiris.username` | Users and tokens, Camera setup, Sign-in and account | Username | 30 | — |
| `jiris.users` | Users and tokens, Recorder menu | Users | 30 | — |
| `jiris.version` | Health, updates and history | Version | 30 | — |
| `jiris.viewer` | User and token role | Viewer | 30 | — |
| `jiris.webhook` | Rules, detection and profiles, API status or error | Webhook | 30 | — |
| `jiris.wed` | Profile weekday button | Wed | 5 | — |
| `jiris.window` | Timeline and export | Window | 30 | — |
| `jiris.zone` | Camera setup, Event list and clip | Zone | 30 | — |
| `jiris.zones` | Camera setup | Zones | 30 | — |
| `push.archive` | APNs system alert | Archive unavailable. Recordings stay on the recorder until recovery | 95 | — |
| `push.archive.body` | APNs alert body | Check the NAS connection or sign-in. Recordings stay on the recorder | 90 | — |
| `push.archive.title` | APNs alert title | Network archive unavailable | 35 | — |
| `push.bear.body` | Camera title, APNs fallback body | Camera reporting bear | 90 | One %@ camera name |
| `push.bear.title` | Detection line, APNs fallback title | Detected bear | 16 | — |
| `push.bicycle.body` | Camera title, APNs fallback body | Camera reporting bicycle | 90 | One %@ camera name |
| `push.bicycle.title` | Detection line, APNs fallback title | Detected bicycle | 16 | — |
| `push.bird.body` | Camera title, APNs fallback body | Camera reporting bird | 90 | One %@ camera name |
| `push.bird.title` | Detection line, APNs fallback title | Detected bird | 16 | — |
| `push.bus.body` | Camera title, APNs fallback body | Camera reporting bus | 90 | One %@ camera name |
| `push.bus.title` | Detection line, APNs fallback title | Detected bus | 16 | — |
| `push.camera_offline` | APNs system alert | Camera offline | 80 | — |
| `push.camera_offline.body` | APNs alert body | Camera that went offline | 90 | One %@ camera name |
| `push.camera_offline.title` | APNs alert title | Camera offline | 35 | No arguments |
| `push.car.body` | Camera title, APNs fallback body | Camera reporting car | 90 | One %@ camera name |
| `push.car.title` | Detection line, APNs fallback title | Detected car | 16 | — |
| `push.cat.body` | Camera title, APNs fallback body | Camera reporting cat | 90 | One %@ camera name |
| `push.cat.title` | Detection line, APNs fallback title | Detected cat | 16 | — |
| `push.disk` | APNs system alert | Disk issue | 80 | — |
| `push.disk.body` | APNs alert body | Check the recording disk | 90 | No arguments |
| `push.disk.title` | APNs alert title | Recording disk problem | 35 | No arguments |
| `push.cow.body` | Camera title, APNs fallback body | Camera reporting cow | 90 | One %@ camera name |
| `push.cow.title` | Detection line, APNs fallback title | Detected cow | 16 | — |
| `push.dog.body` | Camera title, APNs fallback body | Camera reporting dog | 90 | One %@ camera name |
| `push.dog.title` | Detection line, APNs fallback title | Detected dog | 16 | — |
| `push.horse.body` | Camera title, APNs fallback body | Camera reporting horse | 90 | One %@ camera name |
| `push.horse.title` | Detection line, APNs fallback title | Detected horse | 16 | — |
| `push.motion.body` | Camera title, APNs fallback body | Camera reporting motion | 90 | One %@ camera name |
| `push.motion.title` | Detection line, APNs fallback title | Detected motion | 16 | — |
| `push.motorcycle.body` | Camera title, APNs fallback body | Camera reporting motorcycle | 90 | One %@ camera name |
| `push.motorcycle.title` | Detection line, APNs fallback title | Detected motorcycle | 16 | — |
| `push.other.body` | Camera title, APNs fallback body | Camera reporting an unrecognized object | 90 | One %@ camera name |
| `push.other.title` | Detection line, APNs fallback title | Detected an unrecognized object | 16 | — |
| `push.package.body` | Camera title, APNs fallback body | Camera reporting package | 90 | One %@ camera name |
| `push.package.title` | Detection line, APNs fallback title | Detected package | 16 | — |
| `push.person.body` | Camera title, APNs fallback body | Camera reporting person | 90 | One %@ camera name |
| `push.person.title` | Detection line, APNs fallback title | Detected person | 16 | — |
| `push.sheep.body` | Camera title, APNs fallback body | Camera reporting sheep | 90 | One %@ camera name |
| `push.sheep.title` | Detection line, APNs fallback title | Detected sheep | 16 | — |
| `push.truck.body` | Camera title, APNs fallback body | Camera reporting truck | 90 | One %@ camera name |
| `push.truck.title` | Detection line, APNs fallback title | Detected truck | 16 | — |
