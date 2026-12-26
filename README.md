# HA Headless

Install Home Assistant OS on a PC with no keyboard and no screen.

Start the PC from a USB stick, join the Wi-Fi hotspot it opens, and do the rest from your phone.

![The setup page on a phone: pick a Wi-Fi network, pick a drive, watch the install, unplug the stick](docs/setup-page.png)

> [!WARNING]
> The install erases the whole drive you pick. Copy off anything you want to keep first.

> [!NOTE]
> **Early version.** The full install has been tested in a virtual PC with simulated Wi-Fi, but not yet on a range of real PCs and Wi-Fi cards. Reports are welcome in Issues.

This is an unofficial project. It isn't made or endorsed by Home Assistant or the Open Home Foundation. It installs their official Home Assistant OS image.

## Features

- Opens a Wi-Fi hotspot, and the setup page pops up on your phone
- Tests your home Wi-Fi password before anything is erased
- Has Home Assistant OS on the stick, so the install itself needs no internet
- Checks the image before writing it, and checks the drive afterward
- Hides USB sticks and SD cards from the drive list, so you can't erase them by mistake
- Warns you if Secure Boot is on, or if Home Assistant OS has no driver for your Wi-Fi card
- Restarts into Home Assistant OS when you unplug the stick
- Also works over a network cable

## What you need

- A 64-bit Intel or AMD PC with UEFI
- 2 GB of memory (4 GB is better)
- An internal drive of 32 GB or more
- A USB stick of 2 GB or more
- **Secure Boot turned off.** Home Assistant OS can't start with it on.
- A Wi-Fi card that can run a hotspot, or a network cable

The PC also has to start from USB without help. One with an empty drive usually does. If a BIOS setting needs to change, you'll need a keyboard and screen that one time.

## Install

1. Download `ha-headless.img.xz` from [Releases](../../releases).
2. Write it to a USB stick with [balenaEtcher](https://etcher.balena.io). You don't need to unpack it. If Windows then offers to format a drive, choose Cancel.
3. Optional: open the stick's `HA-SETUP` drive and edit `settings.txt` to [change the hotspot name or password](#hotspot-settings).
4. Plug the stick into the PC and turn it on. Wait about two minutes.
5. On your phone, join `HomeAssistant-Setup-XXXX`. The password is `homeassistant`.
6. The setup page opens by itself. If it doesn't, go to `http://10.42.0.1`.
7. Pick your home Wi-Fi and enter its password. The hotspot drops for about a minute during the test, then comes back. Rejoin it if your phone doesn't.
8. Pick the drive, confirm, and wait for the install to finish.
9. Unplug the stick. The PC restarts by itself.
10. Put your phone back on your home Wi-Fi and open `http://homeassistant.local:8123`. The first start downloads Home Assistant, which can take 20 minutes or more.

**With a network cable:** plug it in and open `http://ha-setup.local` from any device on your network. Sign in with the hotspot password.

## Hotspot settings

Edit `settings.txt` on the stick before you start the PC. Empty lines use the default.

| Setting | Default | Notes |
| --- | --- | --- |
| `hotspot_name` | `HomeAssistant-Setup-XXXX` | Up to 32 characters. `XXXX` comes from the PC's network card. |
| `hotspot_password` | `homeassistant` | 8 to 63 characters |
| `country` | none | Two-letter code for Wi-Fi rules, such as `US` |

## Troubleshooting

**The hotspot never shows up**

Give it five minutes, then try a network cable and `http://ha-setup.local`.

- If the page loads, the stick works and the Wi-Fi card is the problem.
- If it doesn't load, the PC probably didn't start from the stick. Connect a screen if you can. It shows the hotspot name, password and address.

**The PC starts Windows instead**

In Windows, hold Shift while you click Restart, choose "Use a device", then pick the USB stick.

**The PC stops with a keyboard error**

Some older PCs do this when no keyboard is connected. Turn that check off in the BIOS.

**No drive is listed**

Check that the drive is internal. If the BIOS uses RAID or Intel RST mode, switch it to AHCI.

**`homeassistant.local:8123` doesn't load**

Give the first start more time. Then look up the PC's address in your router and open `http://<address>:8123`.

## Security

- Anyone in range who knows the hotspot password can open the setup page and erase the PC. The default password is public, so change it if you have close neighbors.
- The setup page uses plain HTTP. On the hotspot, WPA2 encrypts it. Over a network cable, it isn't encrypted.
- The PC deletes nothing until you tick the box and press "Erase and install".

## Build it yourself

On Ubuntu 24.04:

```bash
sudo bash build.sh        # newest stable Home Assistant OS
sudo bash build.sh 18.4   # a certain version
```

The image is saved as `build/ha-headless.img`.

**On GitHub:** open Actions, choose "Build image", and run the workflow. To publish a release with the image attached, push a version tag:

```bash
git tag v0.1.0
git push origin v0.1.0
```

## How it works

| Path | What it does |
| --- | --- |
| `service/` | One Go program for the hotspot, Wi-Fi test, setup page and drive writer |
| `rootfs/` | Settings added to a small Ubuntu 24.04 live system |
| `build.sh` | Downloads Home Assistant OS, checks its SHA-256 and packs the USB image |
| `settings.txt` | The hotspot settings file copied to the stick |
| `test/` | Runs the install in a virtual PC, with and without simulated Wi-Fi |

After writing the drive, the installer saves your Wi-Fi settings in `CONFIG/network/` on the new boot partition. Home Assistant OS imports them on its first start and removes that copy.

### Run the tests

```bash
cd service && go test ./...
```

The virtual PC tests need `qemu-system-x86`, `ovmf`, `mtools`, `hostapd` and `busybox-static`, plus an image that you've already built. Build the simulated phone first:

```bash
(cd test/phone && CGO_ENABLED=0 go build -o ../../build/phone .)
bash test/run-wifi.sh
```

Results are written to `build/vm/serial.log`.

## Credits

- [Home Assistant OS](https://github.com/home-assistant/operating-system), the system this installs
- [Home Assistant Installer](https://github.com/home-assistant/installer), the official installer. Its drive safety rules and Wi-Fi handoff are the model for this one.
