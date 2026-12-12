{ pkgs, ... }:

{
  env = {
    CGO_ENABLED = "0";
    GOTOOLCHAIN = "auto";
  };

  packages = with pkgs; [
    ffmpeg-headless
    go
    delve
    gofumpt
    gopls
    gotools
    git
    lottieconverter
    nixd
    nixfmt
    deadnix
    statix
  ];

  scripts = {
    mx2tg-test.exec = ''
      go test -tags goolm ./...
    '';
    mx2tg-build.exec = ''
      go build -tags goolm -o mx2tg ./cmd/mx2tg
    '';
    mx2tg-run.exec = ''
      go run -tags goolm ./cmd/mx2tg "$@"
    '';
  };
}
