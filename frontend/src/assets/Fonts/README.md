# 随包图标字体 CCGSLIcons

## 这是什么

前端源码里用 **103 个私有区(PUA,U+E000–U+F8FF)码位**画图标 —— 它们原本是 Windows
自带的 **Segoe Fluent Icons / Segoe MDL2 Assets** 的码位(例如 `&#xE73E;` 是复选框
打勾、`&#xE70D;` 是下拉箭头、`&#xE713;` 是齿轮)。那两套都是**微软专有字体**:

- 仓库不能附带它们(法律问题);
- Linux / 浏览器上一般也没装,`fc-match 'Segoe Fluent Icons'` 会落到 DejaVu Sans;
- 结果是这些码位根本没有字形,全部渲染成空白(用户报告的「许多符号都显示成空符号」)。

`CCGSLIcons.woff` / `CCGSLIcons.ttf` 就是解决办法:字形取自 **MIT 许可**的
[Fluent UI System Icons](https://github.com/microsoft/fluentui-system-icons)
(微软官方开源图标集),但**码位被重新落在源码里已经在用的那些 Segoe 码位上**,
所以 40 多个组件文件里的 `&#xE73E;` / `'\uE70D'` 一个字都不用改。

体积:约 20 KB(只含 103 个码位对应的 93 个字形)。

## 许可证

- 字形来源:**Fluent UI System Icons**,MIT License,Copyright (c) Microsoft Corporation。
  全文见同目录 `LICENSE-FluentSystemIcons.txt`。
- 生成物 `CCGSLIcons.woff` / `CCGSLIcons.ttf` 是这些字形的衍生文件,同样按 MIT 分发。
- 生成时写进了 name 表:`nameID 13` = 许可说明,`nameID 14` = 许可链接。
- 本仓库**不再包含**任何 Segoe 字体文件(原来的 `SEGOEICONS.TTF` 已删除)。

> 注意:同属 Fluent 生态的 `@fluentui/font-icons-mdl2`(Fabric MDL2 Assets)
> **不适用** MIT —— 它的 LICENSE 末尾写着「Usage of the fonts and icons referenced in
> Fluent UI React is subject to the terms listed at https://aka.ms/fluentui-assets-license」,
> 指向 Microsoft Fabric Assets License Agreement。所以这里没有用它。

## 映射层在哪

| 文件 | 作用 |
| --- | --- |
| `scripts/icon-map.json` | **映射表**:Segoe 码位 → Fluent UI System Icons 图标基本名 + 备注 |
| `scripts/analyze_icon_map.mjs` | 扫描源码取出码位、解析出具体字形变体、报形状 IoU 供人工复核 |
| `scripts/build_icon_font.mjs` | 按解析结果生成 `.woff` / `.ttf` |
| `frontend/src/styles/theme.css` | `@font-face`(全部带 `unicode-range: U+E000-F8FF`) |

映射表里的每条都逐个核对过,核对方式写在 `icon-map.json` 的 `note` 字段与
本文档「已知偏差」一节。`analyze_icon_map.mjs` 会打印每个码位的形状 IoU,
IoU < 0.5 的会被标记出来。

## 怎么重新生成

```bash
# 1) 准备工具与源字体(都不进仓库)
mkdir -p /tmp/ccgsl-icons/fsi && cd /tmp/ccgsl-icons
npm init -y && npm i fonteditor-core@2 puppeteer
B=https://raw.githubusercontent.com/microsoft/fluentui-system-icons/main/fonts
for f in FluentSystemIcons-Regular.ttf FluentSystemIcons-Regular.json \
         FluentSystemIcons-Filled.ttf  FluentSystemIcons-Filled.json; do
  curl -sfLO "$B/$f" && mv "$f" fsi/
done

# 2) 参照字形:本机 Windows 的 Segoe Fluent Icons,仅用于形状比对,不提交
#    (WSL 下 Windows 盘挂在 /mnt/c;路径按自己的安装位置调整)
cp /mnt/c/Windows/Fonts/SegoeIcons.ttf ref-segoe.ttf

# 3) 解析映射(会打印每个码位的形状 IoU) + 生成字体
#    换成你自己的仓库路径(原来这里写的是某台机器的绝对路径)
REPO="$HOME/CCGSL-for-Linux"
node $REPO/scripts/analyze_icon_map.mjs \
     $REPO/scripts/icon-map.json fsi $REPO/frontend/src icon-map-resolved.json
node $REPO/scripts/build_icon_font.mjs \
     icon-map-resolved.json fsi $REPO/frontend/src/assets/Fonts
```

> 前端 `package.json` 里没有加 `fonteditor-core` / `puppeteer`:它们只在「重新生成图标
> 字体」时用一次,装到临时目录即可,免得给日常 `npm run build` 添依赖。

### 加新图标怎么办

1. 在源码里用了新的 PUA 码位 → 在 `scripts/icon-map.json` 里加一条(码位 → FSI 基本名);
2. 重跑上面第 3 步;
3. `backend/ui-icons-test.ps1`(本机脚本;`backend/*.ps1` 被 `.gitignore` 排除,不在公开仓库里)
   会检查「源码用到的码位」是否都被随包字体覆盖,漏了会失败。

## 已知偏差(逐个核对的结果)

这几条是有意为之,不是疏漏:

| 码位 | 原 Segoe 字形 | 现在用的 | 原因 |
| --- | --- | --- | --- |
| `E0B8` | 一根实心横条 | `zoom_out` | 它在 `WinSemanticZoom` 里是缩小按钮(`aria-label="zoom-out"`),但 Segoe Fluent Icons 在这个码位上画的是一根实心横条 —— 疑似 vendored 组件用错了码位。按语义映射 |
| `E895` | 两个弧形箭头(Sync) | `arrow_sync` | FSI 只有一个环形箭头,形状不同但语义一致 |
| `E799` | 带竖条的方框(AspectRatio) | `arrow_fit` | FSI 没有 `aspect_ratio` |
| `E897` | 裸问号 | `question` | FSI 有裸问号,保真 |
| `E8A0` | 侧栏(OpenPane) | `panel_left` | `WinCommandBar` 把它当 FontDecrease 用,这里按码位原义保留 |
| `E8A1` | 预览链接(PreviewLink) | `text_font_size` | 同上,`WinCommandBar` 把它当 FontIncrease 用 |
| `F13F` | 裸的字母 i | `info` | FSI 没有裸 i;`InfoBadge` 自己是圆形底色,叠加后略有重复 |
| `E915`/`EA3B` | 实心圆点 | `circle_*_filled` | 语义一致,取实心变体 |
| `E73C` | 一道横杠 | `subtract_*_filled` | 复选框方框由 CSS 画,这个字形本身只是半选横杠 |

其余 94 个码位都按 Microsoft 官方 MDL2 图标名对应到 FSI 同名/近义图标,
形状 IoU 见 `analyze_icon_map.mjs` 的输出。
