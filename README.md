# 🩹 banded

a bandcamp downloader for free stuff.

## prerequisites

- `unzip` (optional)

## install

### go

```sh
go install github.com/yaaaarn/banded@latest
```

### nix flake

add to your `flake.nix` inputs:

```nix
banded = {
  url = "github:yaaaarn/banded";
  inputs.nixpkgs.follows = "nixpkgs";
};
```

then add `banded.packages.${system}.default` to your `environment.systemPackages` or home-manager packages.

## usage

```
a bandcamp downloader for free stuff.

Usage:
  banded [flags] URL...

Flags:
      --cookies string    path to cookies.txt
  -c, --country string    country (default "United States")
      --debug             verbose logging
  -d, --dir string        download directory (default ".")
  -e, --email string      email for $0 downloads
      --force             re-download already downloaded albums
  -f, --format string     format (FLAC, V0MP3, 320MP3, AAC, Ogg, ALAC, WAV, AIFF) (default "FLAC")
  -h, --help              help for banded
      --identity string   identity cookie value
  -j, --jobs int          concurrent downloads (default 4)
      --no-unzip          don't unzip downloaded albums
  -v, --version           version for banded
  -z, --zipcode string    zipcode (default "00000")
```

## license

mit
