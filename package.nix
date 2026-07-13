{
  lib,
  buildGoModule,
  unzip,
  makeBinaryWrapper,
}:
buildGoModule {
  pname = "banded";
  version = "unstable";

  src = ./.;

  vendorHash = "sha256-Zwp+YJqyAHRNIxtCZbqPcqvDhi03dhI/Nu+NcaMtg4c=";

  nativeBuildInputs = [ makeBinaryWrapper ];

  postInstall = ''
    wrapProgram $out/bin/banded \
      --prefix PATH : ${lib.makeBinPath [ unzip ]}
  '';

  meta = with lib; {
    description = "a bandcamp downloader for free stuff";
    homepage = "https://github.com/yaaaarn/banded";
    license = licenses.mit;
    mainProgram = "banded";
  };
}
