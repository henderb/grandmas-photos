# Grandma's Photos

A photo finder for Windows 10 and 11, for someone with a lifetime of photos and a drawer full of USB sticks.

- **Browse by year**, or by the folders you already keep.
- **Search in plain words**: `christmas 2015`, `emma beach`, `june 1998`, `stick 3`. Spelling mistakes are fine.
- **Remembers what's on every USB stick and memory card**, even when it's unplugged. Open a photo and it tells you which stick to fetch and where you keep it.
- **Leaves private folders out**, such as anything with "taxes" in the name.
- **Never edits or deletes a photo.** The only thing that moves files is "Tidy the desktop", which asks first and can be undone.
- **Works offline**, with no account.

## Install

Download `GrandmasPhotos.exe` from the [latest release](https://github.com/henderb/grandmas-photos/releases/latest), open it and choose Yes. Windows may say it "protected your PC", because the program isn't signed with a paid certificate: choose **More info**, then **Run anyway**. No administrator is needed unless Windows lacks Microsoft's Visual C++ Runtime, which is downloaded from Microsoft if so.

It updates itself: a new version is downloaded quietly, checked against a signing key, and used the next time the app opens. If a new version won't start, the old one comes back.

## Immich (optional)

In Settings, give it the address of an [Immich](https://immich.app) server and an API key with `asset.read`, `asset.upload`, `asset.view`, `asset.download` and `person.read`. It then:

- sends photos slowly in the background while the app is open,
- adds Immich's picture search ("dog on a beach") below its own results,
- learns the names you give faces in Immich, for searching offline,
- can fetch the full-size photo from Immich when the stick isn't to hand.

It never deletes anything from Immich.

## Where things are kept

`%LOCALAPPDATA%\GrandmasPhotos` holds the catalog (`photos.db`), daily backups, one small picture per photo (about 10 KB each) and `log.txt`.

## For developers

Go, [HTMX](https://htmx.org), [Turso](https://github.com/tursodatabase/turso) (in-process, no server) and WebView2. No CGO, so it builds from any system.

```sh
go test ./...
./build.sh                                    # dist/GrandmasPhotos.exe, with updating off
FAKE_STICKS=/some/folder FAKE_HOME=/some/home PHOTOS_DATA=/tmp/photos go run .   # in a browser; each folder in FAKE_STICKS is a stick
./release.sh                                  # test, build, sign and publish the next version
```

Releases are signed with a private key kept outside the repository, at `~/.config/grandmas-photos/update.key`. **Without it, installed copies can't be updated**, so back it up. To run your own copy, make your own key with `go run ./cmd/sign key > update.pub` and change the address in `release.sh`.

## License

[MIT](LICENSE). Bundled parts keep their own licenses: libheif and libde265 (LGPL 3, in [licenses](licenses), built by [gen2brain/heic](https://github.com/gen2brain/heic)), Atkinson Hyperlegible Next (OFL 1.1), and place names from [GeoNames](https://www.geonames.org) (CC BY 4.0).
