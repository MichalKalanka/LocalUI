<div align="center">

<img src="docs/icon.png" width="96" alt="">

# LocalUI

**Your own AI, right on your computer. One file, no installation.**

Chat with a local model that can search the web and work with your files.

[![Download for Windows](https://img.shields.io/badge/Download-OwnUI.exe-1f6f54?style=for-the-badge)](https://github.com/MichalTheDev/LocalUI/raw/main/OwnUI.exe)

64-bit Windows 10 or 11 · about 25 MB

<img src="docs/chat.png" width="820" alt="A chat where the model checked its answer on the web">

</div>

## What it does

- **Runs on your computer.** The model and your chats stay on your PC. No account or key needed.
- **Searches the web.** When needed, the model looks things up, reads pages and gives you the links. It asks you before it opens an address that did not come from you or from a search. It is free, and you can turn it off.
- **Works in a folder.** Pick a folder, and the model can read, create and edit files in it.
- **Sets itself up.** It picks settings that suit the model and your computer's memory. You can change them with sliders.
- **Uses your graphics card.** Through Vulkan. If that does not work, it runs on the processor.
- **Works with Ollama.** If you have it, its models show up too. It is not required.

## Getting started

1. Download [OwnUI.exe](https://github.com/MichalTheDev/LocalUI/raw/main/OwnUI.exe).
2. Download a model in the `.gguf` format, for example from [Hugging Face](https://huggingface.co/models?library=gguf). The app does not include a model.
3. Run `OwnUI.exe`. It lists the models in the usual folders, and you pick one. If yours is somewhere else, choose it with **Open .gguf…**

> [!NOTE]
> The app is not digitally signed, so Windows may show a warning the first time you run it. Choose **More info**, then **Run anyway**.

> [!TIP]
> The model has to fit in your computer's memory. Start with a smaller one, with a file under 5 GB. Without a graphics card, answers will be slower.

## Working in a folder

<div align="center">
<img src="docs/agent.png" width="820" alt="The model edited a file and shows what it changed">
</div>

For each folder, you choose what the model may do without asking:

| Mode | What happens |
|---|---|
| **Ask every time** | You approve every step, even reading a file. |
| **Auto** | It reads and edits files by itself. It asks before deleting, running commands or doing anything unusual. |
| **Allow everything** | It never asks. Commands can also change things outside the folder. |

You can revert file edits with **Undo this change**, and deleted files go to the recycle bin.

## Privacy

Chats and settings are stored in `%APPDATA%\OwnUI`. Only what the model searches for or opens goes to the internet: search text is sent to DuckDuckGo, or to Bing or Mojeek if that fails. Click **Internet on** to turn this off.

## Building from source

You need [Go](https://go.dev/dl/) 1.27.5 or newer. On Windows:

```powershell
go build -trimpath -ldflags "-H windowsgui -s -w" -o OwnUI.exe .
```

Run the tests with `go test .`

## Licenses

Models run on [llama.cpp](https://github.com/ggml-org/llama.cpp) (MIT). The licenses of the bundled libraries are in [THIRD-PARTY-LICENSES.txt](THIRD-PARTY-LICENSES.txt).

<sub>The pictures show the app with example chats.</sub>
