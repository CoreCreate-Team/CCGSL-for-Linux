package steam

// Official Microsoft .NET 8.0.34 Linux runtime metadata and critical file digests.
var tmodDotnetAssets = map[string]privateDotnetAsset{
	"amd64": {dirName: "dotnet8", url: "https://builds.dotnet.microsoft.com/dotnet/Runtime/8.0.34/dotnet-runtime-8.0.34-linux-x64.tar.gz", bytes: 31312594, expandedBytes: 72413918,
		sha512: "3949c533b04b0f2b8ed7f6a595409806857891de07eca5ff2795c3ffecc5c373c8977ce296ea1124cef0890f8afeb3365a3bb8514d11a91ba79adb5c47c27ddb", files: []privateDotnetFile{
			{"dotnet", "c74333747814ad5fdf5fe643393922001ff2e9019b53e8c075115ee26c9afef2"},
			{"host/fxr/8.0.34/libhostfxr.so", "64c4142189d6f749d981c2454286ff511f7b82af9a8ce262d03535c752a5e21d"},
			{"shared/Microsoft.NETCore.App/8.0.34/Microsoft.NETCore.App.deps.json", "b69f35c5a2c9432a9cb14313a90ecb54f84074be9434700f84ffdc6e829b6e81"},
			{"shared/Microsoft.NETCore.App/8.0.34/System.Private.CoreLib.dll", "b1d9ee654f162d62eb445e8d94584cef4e8c7c276d08f0c44b2fe26f5461598c"},
			{"shared/Microsoft.NETCore.App/8.0.34/libcoreclr.so", "92a78b899cdaa84dc9844cf2916c13a2c75409e86d116c1b9164208f3192ca3c"},
			{"shared/Microsoft.NETCore.App/8.0.34/libhostpolicy.so", "f07dd8a02ce4dd0bedf1e5343cc196ff704caebeb2c8b08a8ac6624702a22fb0"},
		},
	},
	"arm64": {dirName: "dotnet8", url: "https://builds.dotnet.microsoft.com/dotnet/Runtime/8.0.34/dotnet-runtime-8.0.34-linux-arm64.tar.gz", bytes: 29912477, expandedBytes: 78804865,
		sha512: "55a87aaf098481bc73082422a6bbbea0f796347076cfb74c8992685cb75d9a1d334313c9b013d726886086c22be11a234596edc43ecbb5057f585042acbc621d", files: []privateDotnetFile{
			{"dotnet", "e3ce85ffc9063d6cd9a9316c27a2ad0ee3257ad4565f17b80f058469161002c5"},
			{"host/fxr/8.0.34/libhostfxr.so", "e73d5c0ab35cfa3318c5353c0254002f1ba92fa8784c4e40edd701f0bbc9a764"},
			{"shared/Microsoft.NETCore.App/8.0.34/Microsoft.NETCore.App.deps.json", "c1c16a7eff42af2b44632554ef9e3ae93866208a467345d2f0edd473788ca299"},
			{"shared/Microsoft.NETCore.App/8.0.34/System.Private.CoreLib.dll", "d5bce576d7b35ca58b90663068c103d74bb44ef975f85db9b1b45f30346f5ec0"},
			{"shared/Microsoft.NETCore.App/8.0.34/libcoreclr.so", "8c33ea69b3f540ff58a8d4451315393acfa9cdbca2f17c7cee9e40875d43c2db"},
			{"shared/Microsoft.NETCore.App/8.0.34/libhostpolicy.so", "f18f4dbe410bb4b3fb09bd69f6b2150087791c570f7dfc6ace581e9b300f29cf"},
		},
	},
}
