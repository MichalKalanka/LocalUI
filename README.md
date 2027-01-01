<div align="center">

<img src="docs/icon.png" width="96" alt="">

# LocalUI

**Vlastná AI priamo v počítači. Jeden súbor, žiadna inštalácia.**

Chat s lokálnym modelom, ktorý vie hľadať na internete a pracovať s tvojimi súbormi.

[![Stiahnuť pre Windows](https://img.shields.io/badge/Stiahnu%C5%A5-OwnUI.exe-1f6f54?style=for-the-badge)](https://github.com/MichalKalanka/LocalUI/releases/latest/download/OwnUI.exe)

64-bitový Windows 10 alebo 11 · asi 25 MB

<img src="docs/chat.png" width="820" alt="Rozhovor, v ktorom si model overil odpoveď na internete">

</div>

## Čo vie

- **Beží u teba.** Model aj rozhovory zostávajú v počítači. Netreba účet ani kľúč.
- **Hľadá na internete.** Keď treba, model sám vyhľadá informácie, prečíta stránky a uvedie odkazy. Zadarmo a dá sa to vypnúť.
- **Pracuje v priečinku.** Vyberieš priečinok a model v ňom číta, vytvára a upravuje súbory.
- **Nastaví sa sám.** Hodnoty zvolí podľa modelu a pamäte počítača. Zmeniť ich môžeš posuvníkmi.
- **Využije grafickú kartu.** Cez Vulkan. Ak to nejde, počíta procesor.
- **Rozumie si s Ollamou.** Ak ju máš, ponúkne aj jej modely. Nie je však potrebná.

## Ako začať

1. Stiahni [OwnUI.exe](https://github.com/MichalKalanka/LocalUI/releases/latest/download/OwnUI.exe).
2. Stiahni si model vo formáte `.gguf`, napríklad z [Hugging Face](https://huggingface.co/models?library=gguf). Program žiadny model neobsahuje.
3. Spusti `OwnUI.exe`. Model v bežných priečinkoch nájde sám, inak ho vyber cez **Open .gguf…**

> [!NOTE]
> Program nie je digitálne podpísaný, preto môže Windows pri prvom spustení zobraziť varovanie. Pokračuj cez **Ďalšie informácie** a **Spustiť aj tak**.

> [!TIP]
> Model sa musí zmestiť do pamäte. Na začiatok skús menší, so súborom do 5 GB. Bez grafickej karty budú odpovede pomalšie.

## Práca v priečinku

<div align="center">
<img src="docs/agent.png" width="820" alt="Model upravil súbor a ukázal, čo zmenil">
</div>

Pri každom priečinku si vyberieš, čo smie model robiť bez opýtania:

| Režim | Správanie |
|---|---|
| **Ask every time** | Každý krok schvaľuješ, aj čítanie súboru. |
| **Auto** | Súbory číta a upravuje sám. Pred mazaním, príkazmi a nezvyčajnými krokmi sa opýta. |
| **Allow everything** | Nepýta sa na nič. Príkazy môžu meniť aj veci mimo priečinka. |

Úpravy súborov sa dajú vrátiť tlačidlom **Undo this change** a zmazané súbory idú do koša.

## Súkromie

Rozhovory a nastavenia sú uložené v `%APPDATA%\OwnUI`. Na internet ide len to, čo model hľadá alebo otvára: hľadaný text dostane DuckDuckGo, prípadne Bing alebo Mojeek. Tlačidlom **Internet on** to vypneš.

## Zostavenie zo zdrojového kódu

Potrebuješ [Go](https://go.dev/dl/) 1.27.5 alebo novšie. Vo Windowse:

```powershell
go build -trimpath -ldflags "-H windowsgui -s -w" -o OwnUI.exe .
```

Testy spustíš cez `go test .`

## Licencie

Modely poháňa [llama.cpp](https://github.com/ggml-org/llama.cpp) (MIT). Licencie použitých knižníc sú v súbore [THIRD-PARTY-LICENSES.txt](THIRD-PARTY-LICENSES.txt).

<sub>Obrázky ukazujú rozhranie s ukážkovými rozhovormi.</sub>
