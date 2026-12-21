final: _prev: {
  logchef = final.callPackage ./logchef.nix { };
  logchef-cli = final.callPackage ./logchef-cli.nix { };
}
