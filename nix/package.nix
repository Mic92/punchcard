{
  lib,
  buildGoModule,
  version ? "unstable",
}:
buildGoModule {
  pname = "punchcard";
  inherit version;
  src = ../.;

  vendorHash = "sha256-r4OA4wltHIQqIGysmER8Yn/NSKw2MUAK8JZF3ObTf0c=";

  meta = {
    description = "A simple time tracking application";
    homepage = "https://github.com/pinpox/punchcard";
    license = lib.licenses.agpl3Only;
    maintainers = [ lib.maintainers.pinpox ];
    mainProgram = "punchcard";
  };
}
