import UIKit

@MainActor
final class NovelReaderViewController: UIViewController {

    private let book: MediaCard
    private let store: AppStore
    private var currentChapterIndex: Int
    private var chapterData: ReadChapterData

    private var isHUDVisible: Bool = false
    private var isTTSActive: Bool = false
    private var bookmarkedChapters: Set<Int> = []

    // Reading canvas: the chapter one page at a time, turned by swipes and edge taps.
    private let pageHost = UIView()
    private var pageView: UIView?
    private let loadingSpinner = UIActivityIndicatorView(style: .medium)
    /// The chapter laid out for `pageHost`'s size; rebuilt when its text, font, colours or size change.
    private var pages: ChapterPages?
    private var pageIndex = 0
    /// Where to land once `pageHost` has a size to lay the chapter out in.
    private var pendingPageTarget: PageTarget = .first
    private var laidOutSize: CGSize = .zero

    // Persistent minimal footer
    private let footerBar = UIView()
    private let footerChapterLabel = UILabel()
    private let footerProgressLabel = UILabel()

    // Floating Top HUD
    private let topHUD = UIView()
    private let backButton = UIButton(type: .system)
    private let topTitleLabel = UILabel()
    private let ttsButton = UIButton(type: .system)
    private let bookmarkButton = UIButton(type: .system)

    // TTS active indicator pill
    private let ttsBanner = UIView()
    private let ttsBannerLabel = UILabel()

    // Floating Bottom Control Panel
    private let bottomPanel = UIView()
    private let sliderPrevButton = UIButton(type: .system)
    private let chapterSlider = UISlider()
    private let sliderNextButton = UIButton(type: .system)
    private let sliderPreviewLabel = UILabel()

    private let fontDecreaseButton = UIButton(type: .system)
    private let fontSizeLabel = UILabel()
    private let fontIncreaseButton = UIButton(type: .system)
    private var themeSwatchButtons: [UIButton] = []

    private let tocButton = UIButton(type: .system)
    private let autoReadButton = UIButton(type: .system)

    private nonisolated(unsafe) var autoTurnTimer: Timer?

    /// The book's chapters from the core's detail (`EpisodeItem.id` is the chapter's item id).
    private var toc: [EpisodeItem] = []
    private var loadToken = 0
    private var isChapterLoading = false
    private let tts: FanqieAudioPlayer
    private var spokenParagraph: Int?
    /// Whether TTS should go on reading once the next chapter has loaded.
    private var continueTTSAfterLoad = false
    private var usesCore: Bool { store.coreRepository != nil }

    private var accentColor: UIColor { Theme.accent(for: .fanqie) }
    private var paperTheme: ReaderPaperTheme { store.settings.readerPaperTheme }
    private var fontSize: CGFloat { store.settings.readerFontSize }
    /// Auto read's pace in characters a minute; 0 is off.
    private var autoReadCPM: Int { store.settings.readerAutoScrollWPM }

    // MARK: - Init

    init(book: MediaCard, chapterIndex: Int, store: AppStore) {
        self.book = book
        self.store = store
        self.tts = FanqieAudioPlayer(client: store.coreClient)
        self.currentChapterIndex = max(0, chapterIndex)
        self.chapterData = store.coreRepository == nil
            ? store.repository.chapter(for: book, chapterIndex: max(0, chapterIndex))
            : ReadChapterData(
                bookId: book.id, bookTitle: book.title, author: book.author, chapterIndex: max(0, chapterIndex),
                totalChapters: max(book.totalEpisodes, 1), title: book.title, wordCount: 0, paragraphs: [], tocTitles: []
            )
        super.init(nibName: nil, bundle: nil)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    deinit {
        autoTurnTimer?.invalidate()
    }

    override var preferredStatusBarStyle: UIStatusBarStyle {
        paperTheme == .oledInk ? .lightContent : .darkContent
    }

    // MARK: - Lifecycle

    override func viewDidLoad() {
        super.viewDidLoad()
        setupFooter()
        setupReadingCanvas()
        setupTopHUD()
        setupBottomPanel()
        applyPaperTheme()
        renderChapter(at: .first)
        setHUDVisible(false, animated: false)

        tts.onParagraphChanged = { [weak self] index in self?.highlightSpokenParagraph(index) }
        tts.onChapterFinished = { [weak self] in self?.ttsFinishedChapter() }
        tts.onStateChanged = { [weak self] in self?.syncTTSUI() }
        tts.onNotice = { [weak self] message in
            guard let self else { return }
            ToastPresenter.show(message, in: self)
        }
        if usesCore {
            openInitialChapter()
            tts.loadTones(bookId: book.id)
        }
    }

    override func viewDidAppear(_ animated: Bool) {
        super.viewDidAppear(animated)
        store.recordHistory(book)
        syncAutoTurnTimer()
    }

    override func viewDidLayoutSubviews() {
        super.viewDidLayoutSubviews()
        if pageHost.bounds.width > 0, pageHost.bounds.size != laidOutSize {
            relayoutKeepingPlace()
        }
    }

    override func viewWillDisappear(_ animated: Bool) {
        super.viewWillDisappear(animated)
        stopAutoTurnTimer()
        saveProgress()
        if isBeingDismissed || isMovingFromParent { tts.stop() }
    }

    // MARK: - Layout Setup

    private func setupReadingCanvas() {
        pageHost.clipsToBounds = true
        pageHost.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(pageHost)

        let tapGesture = UITapGestureRecognizer(target: self, action: #selector(handleCanvasTap(_:)))
        tapGesture.delegate = self
        view.addGestureRecognizer(tapGesture)
        // Up or left turns forward, down or right back, as phone readers do.
        for direction: UISwipeGestureRecognizer.Direction in [.left, .right, .up, .down] {
            let swipe = UISwipeGestureRecognizer(target: self, action: #selector(handleSwipe(_:)))
            swipe.direction = direction
            swipe.delegate = self
            view.addGestureRecognizer(swipe)
        }

        loadingSpinner.hidesWhenStopped = true
        loadingSpinner.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(loadingSpinner)

        let maxMeasure = pageHost.widthAnchor.constraint(lessThanOrEqualToConstant: 660)
        let maxFrameWidth = pageHost.widthAnchor.constraint(lessThanOrEqualTo: view.widthAnchor, constant: -44)
        let fullWidth = pageHost.widthAnchor.constraint(equalTo: view.widthAnchor, constant: -44)
        fullWidth.priority = UILayoutPriority(999)

        NSLayoutConstraint.activate([
            pageHost.topAnchor.constraint(equalTo: view.safeAreaLayoutGuide.topAnchor, constant: 16),
            pageHost.bottomAnchor.constraint(equalTo: footerBar.topAnchor, constant: -8),
            pageHost.centerXAnchor.constraint(equalTo: view.centerXAnchor),
            maxFrameWidth,
            fullWidth,
            maxMeasure,

            loadingSpinner.centerXAnchor.constraint(equalTo: view.centerXAnchor),
            loadingSpinner.centerYAnchor.constraint(equalTo: view.centerYAnchor),
        ])
    }

    private func setupFooter() {
        footerBar.isUserInteractionEnabled = false
        footerBar.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(footerBar)

        footerChapterLabel.font = Theme.Font.meta()
        footerChapterLabel.lineBreakMode = .byTruncatingTail
        footerChapterLabel.translatesAutoresizingMaskIntoConstraints = false

        footerProgressLabel.font = Theme.Font.tabularMeta(size: 11, weight: .medium)
        footerProgressLabel.textAlignment = .right
        footerProgressLabel.setContentCompressionResistancePriority(.required, for: .horizontal)
        footerProgressLabel.translatesAutoresizingMaskIntoConstraints = false

        footerBar.addSubview(footerChapterLabel)
        footerBar.addSubview(footerProgressLabel)

        NSLayoutConstraint.activate([
            footerBar.leadingAnchor.constraint(equalTo: view.safeAreaLayoutGuide.leadingAnchor, constant: 22),
            footerBar.trailingAnchor.constraint(equalTo: view.safeAreaLayoutGuide.trailingAnchor, constant: -22),
            footerBar.bottomAnchor.constraint(equalTo: view.safeAreaLayoutGuide.bottomAnchor, constant: -4),
            footerBar.heightAnchor.constraint(equalToConstant: 24),

            footerChapterLabel.leadingAnchor.constraint(equalTo: footerBar.leadingAnchor),
            footerChapterLabel.centerYAnchor.constraint(equalTo: footerBar.centerYAnchor),
            footerChapterLabel.trailingAnchor.constraint(lessThanOrEqualTo: footerProgressLabel.leadingAnchor, constant: -12),

            footerProgressLabel.trailingAnchor.constraint(equalTo: footerBar.trailingAnchor),
            footerProgressLabel.centerYAnchor.constraint(equalTo: footerBar.centerYAnchor),
        ])
    }

    private func setupTopHUD() {
        topHUD.translatesAutoresizingMaskIntoConstraints = false
        topHUD.layer.shadowColor = UIColor.black.cgColor
        topHUD.layer.shadowOpacity = 0.08
        topHUD.layer.shadowRadius = 10
        topHUD.layer.shadowOffset = CGSize(width: 0, height: 3)
        view.addSubview(topHUD)

        let row = UIStackView()
        row.axis = .horizontal
        row.alignment = .center
        row.spacing = 6
        row.translatesAutoresizingMaskIntoConstraints = false
        topHUD.addSubview(row)

        configureTopIcon(backButton, symbol: "chevron.backward", action: #selector(didTapBack))

        topTitleLabel.font = .systemFont(ofSize: 16, weight: .semibold)
        topTitleLabel.lineBreakMode = .byTruncatingTail
        topTitleLabel.text = book.title

        configureTopIcon(ttsButton, symbol: "headphones", action: #selector(didTapTTS))
        ttsButton.addGestureRecognizer(UILongPressGestureRecognizer(target: self, action: #selector(didLongPressTTS(_:))))
        configureTopIcon(bookmarkButton, symbol: "bookmark", action: #selector(didTapBookmark))

        row.addArrangedSubview(backButton)
        row.addArrangedSubview(topTitleLabel)
        row.addArrangedSubview(UIView())
        row.addArrangedSubview(ttsButton)
        row.addArrangedSubview(bookmarkButton)

        // Floating TTS badge when active
        ttsBanner.applyContinuousCorners(16)
        ttsBanner.isHidden = true
        ttsBanner.translatesAutoresizingMaskIntoConstraints = false
        ttsBannerLabel.font = Theme.Font.tabularMeta(size: 12, weight: .semibold)
        ttsBannerLabel.textColor = .white
        ttsBannerLabel.lineBreakMode = .byTruncatingTail
        ttsBannerLabel.text = ""
        ttsBanner.addGestureRecognizer(UITapGestureRecognizer(target: self, action: #selector(didTapTTSBanner)))
        ttsBannerLabel.translatesAutoresizingMaskIntoConstraints = false
        ttsBanner.addSubview(ttsBannerLabel)
        view.addSubview(ttsBanner)

        NSLayoutConstraint.activate([
            topHUD.topAnchor.constraint(equalTo: view.topAnchor),
            topHUD.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            topHUD.trailingAnchor.constraint(equalTo: view.trailingAnchor),

            row.topAnchor.constraint(equalTo: view.safeAreaLayoutGuide.topAnchor, constant: 4),
            row.leadingAnchor.constraint(equalTo: topHUD.leadingAnchor, constant: 10),
            row.trailingAnchor.constraint(equalTo: topHUD.trailingAnchor, constant: -10),
            row.bottomAnchor.constraint(equalTo: topHUD.bottomAnchor, constant: -8),
            row.heightAnchor.constraint(equalToConstant: 44),

            ttsBanner.topAnchor.constraint(equalTo: view.safeAreaLayoutGuide.topAnchor, constant: 54),
            ttsBanner.centerXAnchor.constraint(equalTo: view.centerXAnchor),
            ttsBanner.widthAnchor.constraint(lessThanOrEqualTo: view.safeAreaLayoutGuide.widthAnchor, constant: -24),
            ttsBannerLabel.topAnchor.constraint(equalTo: ttsBanner.topAnchor, constant: 6),
            ttsBannerLabel.bottomAnchor.constraint(equalTo: ttsBanner.bottomAnchor, constant: -6),
            ttsBannerLabel.leadingAnchor.constraint(equalTo: ttsBanner.leadingAnchor, constant: 14),
            ttsBannerLabel.trailingAnchor.constraint(equalTo: ttsBanner.trailingAnchor, constant: -14),
        ])
    }

    private func setupBottomPanel() {
        bottomPanel.applyContinuousCorners(Theme.Radius.sheet)
        bottomPanel.layer.maskedCorners = [.layerMinXMinYCorner, .layerMaxXMinYCorner]
        bottomPanel.layer.shadowColor = UIColor.black.cgColor
        bottomPanel.layer.shadowOpacity = 0.16
        bottomPanel.layer.shadowRadius = 18
        bottomPanel.layer.shadowOffset = CGSize(width: 0, height: -4)
        bottomPanel.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(bottomPanel)

        let panelStack = UIStackView()
        panelStack.axis = .vertical
        panelStack.spacing = 14
        panelStack.translatesAutoresizingMaskIntoConstraints = false
        bottomPanel.addSubview(panelStack)

        // Row 1: Chapter progress slider + preview
        sliderPreviewLabel.font = Theme.Font.tabularMeta(size: 12, weight: .medium)
        sliderPreviewLabel.textAlignment = .center

        let sliderRow = UIStackView()
        sliderRow.axis = .horizontal
        sliderRow.alignment = .center
        sliderRow.spacing = 10

        sliderPrevButton.setTitle("上一章", for: .normal)
        sliderPrevButton.titleLabel?.font = .systemFont(ofSize: 13, weight: .medium)
        sliderPrevButton.addTarget(self, action: #selector(didTapPrevChapter), for: .touchUpInside)

        chapterSlider.minimumTrackTintColor = accentColor
        chapterSlider.addTarget(self, action: #selector(chapterSliderChanged), for: .valueChanged)
        chapterSlider.addTarget(self, action: #selector(chapterSliderEnded), for: [.touchUpInside, .touchUpOutside])

        sliderNextButton.setTitle("下一章", for: .normal)
        sliderNextButton.titleLabel?.font = .systemFont(ofSize: 13, weight: .medium)
        sliderNextButton.addTarget(self, action: #selector(didTapNextChapter), for: .touchUpInside)

        sliderRow.addArrangedSubview(sliderPrevButton)
        sliderRow.addArrangedSubview(chapterSlider)
        sliderRow.addArrangedSubview(sliderNextButton)

        // Row 2: Font size + Paper Theme swatches
        let styleRow = UIStackView()
        styleRow.axis = .horizontal
        styleRow.alignment = .center
        styleRow.spacing = 10

        configureFontStepButton(fontDecreaseButton, title: "A-", action: #selector(didTapFontSmaller))
        fontSizeLabel.font = Theme.Font.tabularMeta(size: 13, weight: .semibold)
        fontSizeLabel.textAlignment = .center
        fontSizeLabel.widthAnchor.constraint(equalToConstant: 42).isActive = true
        configureFontStepButton(fontIncreaseButton, title: "A+", action: #selector(didTapFontLarger))

        let fontGroup = UIStackView(arrangedSubviews: [fontDecreaseButton, fontSizeLabel, fontIncreaseButton])
        fontGroup.axis = .horizontal
        fontGroup.alignment = .center
        fontGroup.spacing = 6

        let swatchesGroup = UIStackView()
        swatchesGroup.axis = .horizontal
        swatchesGroup.alignment = .center
        swatchesGroup.spacing = 10

        for (idx, theme) in ReaderPaperTheme.allCases.enumerated() {
            let swatch = UIButton(type: .system)
            swatch.tag = idx
            swatch.layer.cornerRadius = 18
            swatch.clipsToBounds = true
            swatch.translatesAutoresizingMaskIntoConstraints = false
            NSLayoutConstraint.activate([
                swatch.widthAnchor.constraint(equalToConstant: 36),
                swatch.heightAnchor.constraint(equalToConstant: 36),
            ])
            swatch.addTarget(self, action: #selector(didSelectPaperTheme(_:)), for: .touchUpInside)
            swatch.accessibilityLabel = theme.rawValue
            themeSwatchButtons.append(swatch)
            swatchesGroup.addArrangedSubview(swatch)
        }

        styleRow.addArrangedSubview(fontGroup)
        styleRow.addArrangedSubview(UIView())
        styleRow.addArrangedSubview(swatchesGroup)

        // Row 3: TOC / Auto page turn
        let actionsRow = UIStackView()
        actionsRow.axis = .horizontal
        actionsRow.distribution = .fillEqually
        actionsRow.spacing = 10

        configureBottomActionButton(tocButton, symbol: "list.bullet", title: "目录", action: #selector(didTapTOC))
        configureBottomActionButton(autoReadButton, symbol: "book.pages", title: "自动翻页", action: #selector(didTapCycleAutoRead))

        actionsRow.addArrangedSubview(tocButton)
        actionsRow.addArrangedSubview(autoReadButton)

        panelStack.addArrangedSubview(sliderPreviewLabel)
        panelStack.addArrangedSubview(sliderRow)
        panelStack.addArrangedSubview(styleRow)
        panelStack.addArrangedSubview(actionsRow)

        NSLayoutConstraint.activate([
            bottomPanel.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            bottomPanel.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            bottomPanel.bottomAnchor.constraint(equalTo: view.bottomAnchor),

            panelStack.topAnchor.constraint(equalTo: bottomPanel.topAnchor, constant: 16),
            panelStack.leadingAnchor.constraint(equalTo: bottomPanel.leadingAnchor, constant: 20),
            panelStack.trailingAnchor.constraint(equalTo: bottomPanel.trailingAnchor, constant: -20),
            panelStack.bottomAnchor.constraint(equalTo: view.safeAreaLayoutGuide.bottomAnchor, constant: -14),
        ])
    }

    private func configureTopIcon(_ button: UIButton, symbol: String, action: Selector) {
        var cfg = UIButton.Configuration.plain()
        cfg.image = UIImage(
            systemName: symbol,
            withConfiguration: UIImage.SymbolConfiguration(pointSize: 16, weight: .semibold)
        )
        cfg.contentInsets = NSDirectionalEdgeInsets(top: 10, leading: 10, bottom: 10, trailing: 10)
        button.configuration = cfg
        button.addTarget(self, action: action, for: .touchUpInside)
        NSLayoutConstraint.activate([
            button.widthAnchor.constraint(greaterThanOrEqualToConstant: 44),
            button.heightAnchor.constraint(greaterThanOrEqualToConstant: 44),
        ])
    }

    private func configureFontStepButton(_ button: UIButton, title: String, action: Selector) {
        var cfg = UIButton.Configuration.filled()
        cfg.cornerStyle = .capsule
        cfg.contentInsets = NSDirectionalEdgeInsets(top: 8, leading: 14, bottom: 8, trailing: 14)
        cfg.attributedTitle = AttributedString(
            title,
            attributes: AttributeContainer([.font: UIFont.systemFont(ofSize: 14, weight: .semibold)])
        )
        button.configuration = cfg
        button.heightAnchor.constraint(equalToConstant: 36).isActive = true
        button.addTarget(self, action: action, for: .touchUpInside)
    }

    private func configureBottomActionButton(_ button: UIButton, symbol: String, title: String, action: Selector) {
        var cfg = UIButton.Configuration.filled()
        cfg.cornerStyle = .fixed
        cfg.background.cornerRadius = 11
        cfg.image = UIImage(
            systemName: symbol,
            withConfiguration: UIImage.SymbolConfiguration(pointSize: 13, weight: .semibold)
        )
        cfg.imagePadding = 6
        cfg.contentInsets = NSDirectionalEdgeInsets(top: 10, leading: 8, bottom: 10, trailing: 8)
        cfg.attributedTitle = AttributedString(
            title,
            attributes: AttributeContainer([.font: UIFont.systemFont(ofSize: 13, weight: .semibold)])
        )
        button.configuration = cfg
        button.heightAnchor.constraint(equalToConstant: 44).isActive = true
        button.addTarget(self, action: action, for: .touchUpInside)
    }

    // MARK: - Rendering & Theming

    private func applyPaperTheme() {
        let colors = Theme.readerColors(for: paperTheme)
        overrideUserInterfaceStyle = (paperTheme == .oledInk) ? .dark : .light
        setNeedsStatusBarAppearanceUpdate()

        view.backgroundColor = colors.background
        footerBar.backgroundColor = colors.background
        loadingSpinner.color = colors.inkDim
        footerChapterLabel.textColor = colors.inkDim
        footerProgressLabel.textColor = colors.inkDim

        topHUD.backgroundColor = colors.surface.withAlphaComponent(0.96)
        topTitleLabel.textColor = colors.ink
        backButton.tintColor = colors.ink
        ttsButton.tintColor = isTTSActive ? accentColor : colors.ink
        bookmarkButton.tintColor = bookmarkedChapters.contains(currentChapterIndex) ? accentColor : colors.ink
        ttsBanner.backgroundColor = accentColor

        bottomPanel.backgroundColor = colors.surface.withAlphaComponent(0.98)
        sliderPreviewLabel.textColor = colors.inkDim
        sliderPrevButton.setTitleColor(colors.ink, for: .normal)
        sliderNextButton.setTitleColor(colors.ink, for: .normal)
        chapterSlider.maximumTrackTintColor = colors.inkDim.withAlphaComponent(0.25)
        fontSizeLabel.textColor = colors.ink

        for btn in [fontDecreaseButton, fontIncreaseButton, tocButton, autoReadButton] {
            var cfg = btn.configuration
            cfg?.baseBackgroundColor = colors.background
            cfg?.baseForegroundColor = colors.ink
            btn.configuration = cfg
        }

        for (idx, theme) in ReaderPaperTheme.allCases.enumerated() where themeSwatchButtons.indices.contains(idx) {
            let swatch = themeSwatchButtons[idx]
            let swatchColors = Theme.readerColors(for: theme)
            let isSelected = theme == paperTheme
            swatch.backgroundColor = swatchColors.background
            swatch.layer.borderWidth = isSelected ? 2.5 : 1.0
            swatch.layer.borderColor = (isSelected ? accentColor : colors.inkDim.withAlphaComponent(0.35)).cgColor
            swatch.tintColor = swatchColors.ink
            swatch.setImage(
                isSelected ? UIImage(systemName: "checkmark", withConfiguration: UIImage.SymbolConfiguration(pointSize: 13, weight: .bold)) : nil,
                for: .normal
            )
        }

        refreshControlStates()
        // The page colours are in the laid-out text.
        relayoutKeepingPlace()
    }

    /// Chapter titles for the slider and TOC: the core's episode list, else the catalogue's.
    private var chapterTitles: [String] {
        toc.isEmpty ? chapterData.tocTitles : toc.map(\.title)
    }

    private var chapterCount: Int {
        max(chapterData.totalChapters, chapterTitles.count, 1)
    }

    private var hasPrevChapter: Bool {
        usesCore ? !chapterData.prevItemId.isEmpty : currentChapterIndex > 0
    }

    private var hasNextChapter: Bool {
        usesCore ? !chapterData.nextItemId.isEmpty : currentChapterIndex + 1 < chapterTitles.count
    }

    /// Shows `chapterData` at the page `target` names, turning to it when `turn` says how.
    private func renderChapter(at target: PageTarget, turn: PageTurn? = nil) {
        footerChapterLabel.text = chapterData.title

        let maxTocIdx = max(1, chapterCount - 1)
        chapterSlider.minimumValue = 0
        chapterSlider.maximumValue = Float(maxTocIdx)
        chapterSlider.value = Float(min(currentChapterIndex, maxTocIdx))
        chapterSlider.isEnabled = !usesCore || !toc.isEmpty
        sliderPreviewLabel.text = "\(chapterData.title)  (\(currentChapterIndex + 1)/\(chapterCount))"

        refreshBookmarkVisual()
        layoutChapter(at: target, turn: turn)
    }

    // MARK: - Pages

    /// The chapter as one text: title, byline and any notice, then the paragraphs, with where each
    /// paragraph starts so progress and TTS can name one.
    private func chapterText() -> (NSAttributedString, [Int]) {
        let colors = Theme.readerColors(for: paperTheme)
        let text = NSMutableAttributedString()
        func append(_ string: String, font: UIFont, color: UIColor, style: NSParagraphStyle) {
            if text.length > 0 { text.append(NSAttributedString(string: "\n")) }
            text.append(NSAttributedString(string: string, attributes: [.font: font, .foregroundColor: color, .paragraphStyle: style]))
        }
        func style(spacingAfter: CGFloat, indent: CGFloat = 0, lineSpacing: CGFloat = 0) -> NSParagraphStyle {
            let style = NSMutableParagraphStyle()
            style.paragraphSpacing = spacingAfter
            style.firstLineHeadIndent = indent
            style.lineSpacing = lineSpacing
            style.lineBreakMode = .byWordWrapping
            return style
        }

        append(chapterData.title, font: .systemFont(ofSize: min(fontSize + 6, 30), weight: .bold), color: colors.ink, style: style(spacingAfter: 6))
        let author = chapterData.author.isEmpty ? book.author : chapterData.author
        let meta = [author, chapterData.wordCount > 0 ? "本章约 \(chapterData.wordCount) 字" : ""].filter { !$0.isEmpty }.joined(separator: " · ")
        if !meta.isEmpty {
            append(meta, font: Theme.Font.meta(), color: colors.inkDim, style: style(spacingAfter: fontSize * 1.1))
        }
        let notice = chapterData.locked && chapterData.notice.isEmpty ? "本章为付费章节，暂时无法阅读" : chapterData.notice
        if !notice.isEmpty {
            append(notice, font: .systemFont(ofSize: 14, weight: .medium), color: accentColor, style: style(spacingAfter: fontSize))
        }

        let bodyFont = UIFont(name: "PingFangSC-Regular", size: fontSize) ?? .systemFont(ofSize: fontSize, weight: .regular)
        let body = style(spacingAfter: fontSize * 0.85, indent: fontSize * 2, lineSpacing: fontSize * 0.65)
        var starts: [Int] = []
        for paragraph in chapterData.locked ? [] : chapterData.paragraphs {
            starts.append(text.length + (text.length > 0 ? 1 : 0))
            append(paragraph, font: bodyFont, color: colors.ink, style: body)
        }
        return (text, starts)
    }

    /// Lays the chapter out for the page size and shows the page `target` names.
    private func layoutChapter(at target: PageTarget, turn: PageTurn? = nil) {
        let size = pageHost.bounds.size
        guard size.width > 0, size.height > 0 else {
            pendingPageTarget = target
            return
        }
        laidOutSize = size
        let (text, starts) = chapterText()
        let laidOut = ChapterPages(
            text: text, paragraphStarts: starts, pageSize: size,
            background: Theme.readerColors(for: paperTheme).background
        )
        laidOut.highlight(paragraph: spokenParagraph, color: accentColor.withAlphaComponent(0.16))
        pages = laidOut
        showPage(laidOut.index(for: target), turn: turn)
    }

    /// Lays the chapter out again (new font, colours or size) on the page holding the first
    /// character of the one on screen.
    private func relayoutKeepingPlace() {
        guard let pages else {
            layoutChapter(at: pendingPageTarget)
            return
        }
        layoutChapter(at: .character(pages.characterRange(of: pageIndex).location))
    }

    private func showPage(_ index: Int, turn: PageTurn? = nil) {
        guard let pages else { return }
        pageIndex = min(max(0, index), pages.count - 1)
        let incoming = pages.view(for: pageIndex)
        let outgoing = pageView
        incoming.frame = pageHost.bounds
        incoming.transform = .identity
        incoming.alpha = 1
        pageHost.addSubview(incoming)
        pageView = incoming

        if let turn, let outgoing, outgoing !== incoming {
            // The new page slides in from the side the finger left; the old one goes the other way.
            let distance = turn.vertical ? pageHost.bounds.height : pageHost.bounds.width
            let sign: CGFloat = turn.forward ? 1 : -1
            let shift = { (amount: CGFloat) in
                turn.vertical ? CGAffineTransform(translationX: 0, y: amount) : CGAffineTransform(translationX: amount, y: 0)
            }
            incoming.transform = shift(sign * distance)
            UIView.animate(withDuration: 0.26, delay: 0, options: [.curveEaseOut]) {
                incoming.transform = .identity
                outgoing.transform = shift(-sign * distance * 0.35)
                outgoing.alpha = 0
            } completion: { _ in
                if outgoing !== self.pageView { outgoing.removeFromSuperview() }
                outgoing.transform = .identity
                outgoing.alpha = 1
            }
        } else if outgoing !== incoming {
            outgoing?.removeFromSuperview()
        }

        footerProgressLabel.text = "第 \(currentChapterIndex + 1)/\(chapterCount) 章 · \(pageIndex + 1)/\(pages.count) 页"
        fontSizeLabel.text = "\(Int(fontSize))"
        syncAutoTurnTimer()
    }

    /// One page on, or into the next chapter's first page; back lands on the previous chapter's last.
    private func turnPage(forward: Bool, vertical: Bool) {
        guard let pages, !isChapterLoading else { return }
        let turn = PageTurn(forward: forward, vertical: vertical)
        if forward {
            if pageIndex + 1 < pages.count {
                showPage(pageIndex + 1, turn: turn)
                saveProgress()
            } else if hasNextChapter {
                transitionToChapter(currentChapterIndex + 1, landing: .first, turn: turn)
            } else {
                ToastPresenter.show("已是最新章节", in: self)
            }
        } else {
            if pageIndex > 0 {
                showPage(pageIndex - 1, turn: turn)
                saveProgress()
            } else if hasPrevChapter {
                transitionToChapter(currentChapterIndex - 1, landing: .last, turn: turn)
            } else {
                ToastPresenter.show("已是第一页", in: self)
            }
        }
    }

    // MARK: - Core chapters

    /// The chapter the reader opened with: where the book was left (an empty item id lets the core
    /// resume, paragraph included) unless another chapter was asked for, which maps through the TOC.
    private func openInitialChapter() {
        guard let repository = store.coreRepository else { return }
        let requested = currentChapterIndex
        let resumes = requested == 0 || requested == max(0, book.episode - 1)
        if resumes {
            loadChapter(itemId: "")
        } else {
            isChapterLoading = true
            loadingSpinner.startAnimating()
        }
        let book = book
        Task { [weak self] in
            let detail = try? await repository.detail(for: book)
            guard let self else { return }
            self.toc = detail?.routes.first?.episodes ?? []
            if !resumes {
                let itemId = self.toc.indices.contains(requested) ? self.toc[requested].id : ""
                self.loadChapter(itemId: itemId)
            } else if !self.isChapterLoading {
                // The TOC fills in the chapter count; stay on the page.
                self.renderChapter(at: .character(self.pages.map { $0.characterRange(of: self.pageIndex).location } ?? 0))
            }
        }
    }

    /// Fetches chapter `itemId` ("" for where the book was left, at its paragraph) and shows it at
    /// `landing`, turning to it when `turn` says how.
    private func loadChapter(itemId: String, landing: PageTarget = .first, turn: PageTurn? = nil) {
        guard let repository = store.coreRepository else { return }
        saveProgress()
        loadToken += 1
        let token = loadToken
        isChapterLoading = true
        loadingSpinner.startAnimating()
        let bookId = book.id
        Task { [weak self] in
            do {
                let chapter = try await repository.chapter(bookId: bookId, itemId: itemId)
                guard let self, token == self.loadToken else { return }
                self.finishLoading()
                self.chapterData = chapter
                self.currentChapterIndex = chapter.chapterIndex
                self.tts.loadTones(bookId: chapter.bookId.isEmpty ? bookId : chapter.bookId)
                self.renderChapter(at: itemId.isEmpty ? .paragraph(chapter.resumeParagraph) : landing, turn: turn)
                self.saveProgress()
                if self.continueTTSAfterLoad {
                    self.continueTTSAfterLoad = false
                    self.startTTS(fromParagraph: 0)
                }
            } catch {
                guard let self, token == self.loadToken else { return }
                self.finishLoading()
                self.continueTTSAfterLoad = false
                self.syncTTSUI()
                ToastPresenter.show("章节加载失败：\(PlaybackEngine.message(for: error))", in: self)
            }
        }
    }

    private func finishLoading() {
        isChapterLoading = false
        loadingSpinner.stopAnimating()
    }

    /// The paragraph the page on screen starts in.
    private var visibleParagraph: Int {
        guard let pages else { return 0 }
        return pages.paragraph(containing: pages.characterRange(of: pageIndex).location)
    }

    private func saveProgress() {
        guard let client = store.coreClient, !chapterData.itemId.isEmpty, !isChapterLoading else { return }
        let progress = CoreReadProgress(
            bookId: chapterData.bookId.isEmpty ? book.id : chapterData.bookId,
            itemId: chapterData.itemId,
            paragraph: spokenParagraph ?? visibleParagraph
        )
        Task { try? await client.saveReadProgress(progress) }
    }

    // MARK: - TTS

    /// Marks the paragraph being read and turns to its page when it starts on another.
    private func highlightSpokenParagraph(_ index: Int) {
        spokenParagraph = index
        renderParagraphHighlight()
        guard let pages else { return }
        let page = pages.index(for: .paragraph(index))
        if page != pageIndex {
            showPage(page, turn: PageTurn(forward: page > pageIndex, vertical: false))
        }
    }

    private func renderParagraphHighlight() {
        pages?.highlight(paragraph: spokenParagraph, color: accentColor.withAlphaComponent(0.16))
    }

    private func ttsFinishedChapter() {
        spokenParagraph = nil
        renderParagraphHighlight()
        guard hasNextChapter else {
            setTTSActive(false)
            ToastPresenter.show("已读完最新章节", in: self)
            return
        }
        let turn = PageTurn(forward: true, vertical: false)
        if usesCore {
            continueTTSAfterLoad = true
            syncTTSUI()
            loadChapter(itemId: chapterData.nextItemId, turn: turn)
        } else {
            transitionToChapter(currentChapterIndex + 1, turn: turn)
            startTTS(fromParagraph: 0)
        }
    }

    private func startTTS(fromParagraph paragraph: Int) {
        let bookId = chapterData.bookId.isEmpty ? book.id : chapterData.bookId
        tts.start(
            bookId: bookId,
            itemId: chapterData.itemId,
            paragraphs: chapterData.paragraphs,
            fromParagraph: paragraph
        )
    }

    private func setTTSActive(_ active: Bool) {
        isTTSActive = active
        if active {
            startTTS(fromParagraph: visibleParagraph)
        } else {
            continueTTSAfterLoad = false
            tts.stop()
            spokenParagraph = nil
            renderParagraphHighlight()
        }
        syncTTSUI()
    }

    private func syncTTSUI() {
        let active = tts.isActive || continueTTSAfterLoad
        isTTSActive = active
        ttsBanner.isHidden = !active
        ttsButton.tintColor = active ? accentColor : Theme.readerColors(for: paperTheme).ink
        let text = tts.bannerText
        if !text.isEmpty {
            ttsBannerLabel.text = text
        } else if continueTTSAfterLoad {
            ttsBannerLabel.text = "♪ 正在加载下一章…"
        }
    }

    private func refreshControlStates() {
        let colors = Theme.readerColors(for: paperTheme)
        fontSizeLabel.text = "\(Int(fontSize))"

        let autoTitle: String
        switch autoReadCPM {
        case 180: autoTitle = "自动翻页 · 慢"
        case 260: autoTitle = "自动翻页 · 中"
        case 380: autoTitle = "自动翻页 · 快"
        default: autoTitle = "自动翻页"
        }
        var autoCfg = autoReadButton.configuration
        autoCfg?.attributedTitle = AttributedString(
            autoTitle,
            attributes: AttributeContainer([.font: UIFont.systemFont(ofSize: 13, weight: .semibold)])
        )
        autoCfg?.baseForegroundColor = autoReadCPM > 0 ? accentColor : colors.ink
        autoReadButton.configuration = autoCfg
    }

    private func refreshBookmarkVisual() {
        let marked = bookmarkedChapters.contains(currentChapterIndex)
        var cfg = bookmarkButton.configuration
        cfg?.image = UIImage(
            systemName: marked ? "bookmark.fill" : "bookmark",
            withConfiguration: UIImage.SymbolConfiguration(pointSize: 16, weight: .semibold)
        )
        bookmarkButton.configuration = cfg
        bookmarkButton.tintColor = marked ? accentColor : Theme.readerColors(for: paperTheme).ink
    }

    private func setHUDVisible(_ visible: Bool, animated: Bool) {
        isHUDVisible = visible
        let apply = {
            self.topHUD.alpha = visible ? 1 : 0
            self.topHUD.transform = visible ? .identity : CGAffineTransform(translationX: 0, y: -16)
            self.bottomPanel.alpha = visible ? 1 : 0
            self.bottomPanel.transform = visible ? .identity : CGAffineTransform(translationX: 0, y: 24)
        }
        if animated {
            UIView.animate(withDuration: 0.24, delay: 0, options: [.curveEaseOut], animations: apply)
        } else {
            apply()
        }
        topHUD.isUserInteractionEnabled = visible
        bottomPanel.isUserInteractionEnabled = visible
        syncAutoTurnTimer()
    }

    private func transitionToChapter(_ index: Int, landing: PageTarget = .first, turn: PageTurn? = nil) {
        let clamped = min(max(0, index), chapterCount - 1)
        guard clamped != currentChapterIndex else { return }
        if usesCore {
            let itemId: String
            if clamped == currentChapterIndex + 1, hasNextChapter {
                itemId = chapterData.nextItemId
            } else if clamped == currentChapterIndex - 1, hasPrevChapter {
                itemId = chapterData.prevItemId
            } else if toc.indices.contains(clamped) {
                itemId = toc[clamped].id
            } else {
                return
            }
            if isTTSActive { setTTSActive(false) }
            loadChapter(itemId: itemId, landing: landing, turn: turn)
            return
        }
        currentChapterIndex = clamped
        chapterData = store.repository.chapter(for: book, chapterIndex: clamped)
        renderChapter(at: landing, turn: turn)
    }

    // MARK: - Auto page turn

    /// Turns the page after the time its text takes at the chosen pace (at least four seconds).
    private func syncAutoTurnTimer() {
        stopAutoTurnTimer()
        guard autoReadCPM > 0, !isHUDVisible, !isChapterLoading, let pages else { return }
        let characters = Double(pages.characterRange(of: pageIndex).length)
        let seconds = max(4, characters / (Double(autoReadCPM) / 60))
        autoTurnTimer = Timer.scheduledTimer(withTimeInterval: seconds, repeats: false) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.autoTurnPage()
            }
        }
    }

    private func stopAutoTurnTimer() {
        autoTurnTimer?.invalidate()
        autoTurnTimer = nil
    }

    private func autoTurnPage() {
        guard let pages else { return }
        if pageIndex + 1 < pages.count || hasNextChapter {
            turnPage(forward: true, vertical: false)
        } else {
            store.settings.readerAutoScrollWPM = 0
            refreshControlStates()
            ToastPresenter.show("已读到最新章节，自动翻页已关闭", in: self)
        }
    }

    // MARK: - Actions

    /// The outer thirds turn the page; the middle, or any tap while the menus show, toggles them.
    @objc private func handleCanvasTap(_ gesture: UITapGestureRecognizer) {
        let x = gesture.location(in: view).x
        let width = max(view.bounds.width, 1)
        if !isHUDVisible && x < width * 0.3 {
            turnPage(forward: false, vertical: false)
        } else if !isHUDVisible && x > width * 0.7 {
            turnPage(forward: true, vertical: false)
        } else {
            setHUDVisible(!isHUDVisible, animated: true)
        }
    }

    /// Up or left is the next page, down or right the previous one.
    @objc private func handleSwipe(_ gesture: UISwipeGestureRecognizer) {
        if isHUDVisible {
            setHUDVisible(false, animated: true)
            return
        }
        switch gesture.direction {
        case .left: turnPage(forward: true, vertical: false)
        case .right: turnPage(forward: false, vertical: false)
        case .up: turnPage(forward: true, vertical: true)
        case .down: turnPage(forward: false, vertical: true)
        default: break
        }
    }

    @objc private func didTapBack() {
        stopAutoTurnTimer()
        dismiss(animated: true)
    }

    @objc private func didTapTTSBanner() {
        presentTTSMenu(sourceView: ttsBanner)
    }

    @objc private func didLongPressTTS(_ gesture: UILongPressGestureRecognizer) {
        guard gesture.state == .began else { return }
        presentTTSMenu(sourceView: ttsButton)
    }

    @objc private func didTapTTS() {
        if tts.isActive, tts.isPaused {
            tts.resume()
            ToastPresenter.show("继续朗读", in: self)
            return
        }
        guard isTTSActive || !chapterData.paragraphs.isEmpty else {
            ToastPresenter.show("本章没有可朗读的正文", in: self)
            return
        }
        let willStart = !isTTSActive
        setTTSActive(willStart)
        ToastPresenter.show(willStart ? "已开启番茄听书朗读" : "已停止听书朗读", in: self)
    }

    private func presentTTSMenu(sourceView: UIView) {
        if usesCore, tts.tones.isEmpty {
            let bookId = chapterData.bookId.isEmpty ? book.id : chapterData.bookId
            tts.loadTones(bookId: bookId)
        }
        let summary = tts.bannerText.isEmpty
            ? "当前音色：\(tts.activeToneLabel) · \(FanqieAudioPlayer.formatSpeed(tts.speed))"
            : tts.bannerText
        let sheet = UIAlertController(title: "番茄听书", message: summary, preferredStyle: .actionSheet)

        if tts.isActive {
            let toggleTitle = tts.isPaused ? "继续朗读" : "暂停朗读"
            sheet.addAction(UIAlertAction(title: toggleTitle, style: .default) { [weak self] _ in
                guard let self else { return }
                if self.tts.isPaused { self.tts.resume() } else { self.tts.pause() }
            })
            sheet.addAction(UIAlertAction(title: "上一段", style: .default) { [weak self] _ in
                self?.tts.stepParagraph(-1)
            })
            sheet.addAction(UIAlertAction(title: "下一段", style: .default) { [weak self] _ in
                self?.tts.stepParagraph(1)
            })
        } else if !chapterData.paragraphs.isEmpty {
            sheet.addAction(UIAlertAction(title: "开始朗读", style: .default) { [weak self] _ in
                self?.setTTSActive(true)
            })
        }

        if usesCore {
            let toneLabel = tts.provider == .official ? tts.activeToneLabel : "系统离线语音"
            sheet.addAction(UIAlertAction(title: "官方音色 · \(toneLabel)", style: .default) { [weak self] _ in
                self?.presentTTSTonePicker(sourceView: sourceView)
            })

            let streamMark = tts.preferStreamTTS ? "✓ " : ""
            sheet.addAction(UIAlertAction(title: "\(streamMark)逐句流式合成（需登录）", style: .default) { [weak self] _ in
                guard let self else { return }
                let next = !self.tts.preferStreamTTS
                self.tts.setPreferStreamTTS(next)
                ToastPresenter.show(next ? "已开启逐句流式合成" : "已切换为整章官方朗读", in: self)
            })

            let switchTitle = tts.provider == .official ? "切换为系统离线语音" : "切换为官方智能朗读"
            sheet.addAction(UIAlertAction(title: switchTitle, style: .default) { [weak self] _ in
                guard let self else { return }
                let next: FanqieTTSProvider = self.tts.provider == .official ? .system : .official
                self.tts.setProvider(next)
                ToastPresenter.show(next == .official ? "已切换为官方智能朗读" : "已切换为系统离线语音", in: self)
            })
        }

        sheet.addAction(UIAlertAction(title: "语速 · \(FanqieAudioPlayer.formatSpeed(tts.speed))", style: .default) { [weak self] _ in
            self?.presentTTSSpeedPicker(sourceView: sourceView)
        })

        if isTTSActive {
            sheet.addAction(UIAlertAction(title: "停止朗读", style: .destructive) { [weak self] _ in
                guard let self else { return }
                self.setTTSActive(false)
                ToastPresenter.show("已停止听书朗读", in: self)
            })
        }

        sheet.addAction(UIAlertAction(title: "取消", style: .cancel))
        configurePopover(sheet, sourceView: sourceView)
        present(sheet, animated: true)
    }

    private func presentTTSTonePicker(sourceView: UIView) {
        let sheet = UIAlertController(title: "选择官方音色", message: nil, preferredStyle: .actionSheet)
        for tone in tts.availableTones {
            let isCurrent = tts.provider == .official && tone.id == tts.toneId
            let mark = isCurrent ? "✓ " : ""
            let badge = tone.badge.isEmpty ? "" : " · \(tone.badge)"
            sheet.addAction(UIAlertAction(title: "\(mark)\(tone.displayLabel)\(badge)", style: .default) { [weak self] _ in
                guard let self else { return }
                self.tts.selectTone(tone.id)
                ToastPresenter.show("已选择音色：\(tone.displayLabel)", in: self)
            })
        }
        sheet.addAction(UIAlertAction(title: "取消", style: .cancel))
        configurePopover(sheet, sourceView: sourceView)
        present(sheet, animated: true)
    }

    private func presentTTSSpeedPicker(sourceView: UIView) {
        let sheet = UIAlertController(title: "朗读语速", message: nil, preferredStyle: .actionSheet)
        for preset in FanqieAudioPlayer.speedPresets {
            let isCurrent = abs(tts.speed - preset) < 0.01
            let title = "\(isCurrent ? "✓ " : "")\(FanqieAudioPlayer.formatSpeed(preset))"
            sheet.addAction(UIAlertAction(title: title, style: .default) { [weak self] _ in
                self?.tts.setSpeed(preset)
            })
        }
        sheet.addAction(UIAlertAction(title: "取消", style: .cancel))
        configurePopover(sheet, sourceView: sourceView)
        present(sheet, animated: true)
    }

    private func configurePopover(_ controller: UIAlertController, sourceView: UIView) {
        if let popover = controller.popoverPresentationController {
            popover.sourceView = sourceView
            popover.sourceRect = sourceView.bounds
        }
    }

    @objc private func didTapBookmark() {
        if bookmarkedChapters.contains(currentChapterIndex) {
            bookmarkedChapters.remove(currentChapterIndex)
            ToastPresenter.show("已移除本章书签", in: self)
        } else {
            bookmarkedChapters.insert(currentChapterIndex)
            if !store.isCollected(book) {
                _ = store.toggleCollection(book)
            }
            ToastPresenter.show("已添加书签 · 第 \(currentChapterIndex + 1) 章", in: self)
        }
        refreshBookmarkVisual()
    }

    @objc private func didTapPrevChapter() {
        guard hasPrevChapter else {
            ToastPresenter.show("已是第一章", in: self)
            return
        }
        transitionToChapter(currentChapterIndex - 1, turn: PageTurn(forward: false, vertical: false))
    }

    @objc private func didTapNextChapter() {
        guard hasNextChapter else {
            ToastPresenter.show("已是最新章节", in: self)
            return
        }
        transitionToChapter(currentChapterIndex + 1, turn: PageTurn(forward: true, vertical: false))
    }

    @objc private func chapterSliderChanged() {
        let idx = Int(round(chapterSlider.value))
        let titles = chapterTitles
        if titles.indices.contains(idx) {
            sliderPreviewLabel.text = "\(titles[idx])  (\(idx + 1)/\(titles.count))"
        }
    }

    @objc private func chapterSliderEnded() {
        let idx = Int(round(chapterSlider.value))
        transitionToChapter(idx)
    }

    @objc private func didTapFontSmaller() {
        store.settings.readerFontSize = max(14, fontSize - 2)
        refreshControlStates()
        relayoutKeepingPlace()
    }

    @objc private func didTapFontLarger() {
        store.settings.readerFontSize = min(28, fontSize + 2)
        refreshControlStates()
        relayoutKeepingPlace()
    }

    @objc private func didSelectPaperTheme(_ sender: UIButton) {
        let all = ReaderPaperTheme.allCases
        guard all.indices.contains(sender.tag) else { return }
        store.settings.readerPaperTheme = all[sender.tag]
        applyPaperTheme()
    }

    @objc private func didTapTOC() {
        let tocVC = ReaderTOCViewController(
            bookTitle: book.title,
            titles: chapterTitles,
            currentIndex: currentChapterIndex,
            paperTheme: paperTheme,
            accent: accentColor
        ) { [weak self] selectedIdx in
            self?.transitionToChapter(selectedIdx)
            self?.setHUDVisible(false, animated: true)
        }
        let nav = UINavigationController(rootViewController: tocVC)
        if let sheet = nav.sheetPresentationController {
            sheet.detents = [.medium(), .large()]
            sheet.prefersGrabberVisible = true
            sheet.preferredCornerRadius = Theme.Radius.sheet
        }
        present(nav, animated: true)
    }

    @objc private func didTapCycleAutoRead() {
        let speeds = [0, 180, 260, 380]
        let idx = speeds.firstIndex(of: autoReadCPM) ?? 0
        let next = speeds[(idx + 1) % speeds.count]
        store.settings.readerAutoScrollWPM = next
        refreshControlStates()
        if next > 0 {
            setHUDVisible(false, animated: true)
            ToastPresenter.show("自动翻页已开启（\(next) 字/分）", in: self)
        } else {
            stopAutoTurnTimer()
            ToastPresenter.show("自动翻页已关闭", in: self)
        }
    }
}

extension NovelReaderViewController: UIGestureRecognizerDelegate {
    /// Page taps and swipes belong to the page: not to a control, nor to the menus over it.
    func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldReceive touch: UITouch) -> Bool {
        var view: UIView? = touch.view
        while let current = view {
            if current is UIControl || current === topHUD || current === bottomPanel || current === ttsBanner {
                return false
            }
            view = current.superview
        }
        return true
    }
}

// MARK: - Internal TOC Sheet

@MainActor
private final class ReaderTOCViewController: UITableViewController {
    private let bookTitle: String
    private let titles: [String]
    private let currentIndex: Int
    private let paperTheme: ReaderPaperTheme
    private let accent: UIColor
    private let onSelect: (Int) -> Void

    private var reversedOrder: Bool = false

    init(
        bookTitle: String,
        titles: [String],
        currentIndex: Int,
        paperTheme: ReaderPaperTheme,
        accent: UIColor,
        onSelect: @escaping (Int) -> Void
    ) {
        self.bookTitle = bookTitle
        self.titles = titles
        self.currentIndex = currentIndex
        self.paperTheme = paperTheme
        self.accent = accent
        self.onSelect = onSelect
        super.init(style: .plain)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidLoad() {
        super.viewDidLoad()
        let colors = Theme.readerColors(for: paperTheme)
        overrideUserInterfaceStyle = (paperTheme == .oledInk) ? .dark : .light
        view.backgroundColor = colors.background
        tableView.backgroundColor = colors.background
        tableView.separatorColor = colors.inkDim.withAlphaComponent(0.18)
        tableView.rowHeight = 50
        tableView.register(UITableViewCell.self, forCellReuseIdentifier: "toc")

        navigationItem.title = "目录 · \(bookTitle)"
        navigationItem.rightBarButtonItem = UIBarButtonItem(
            title: "倒序",
            style: .plain,
            target: self,
            action: #selector(didTapReverse)
        )
        navigationItem.rightBarButtonItem?.tintColor = accent
    }

    override func viewDidAppear(_ animated: Bool) {
        super.viewDidAppear(animated)
        let row = reversedOrder ? (titles.count - 1 - currentIndex) : currentIndex
        if row >= 0 && row < titles.count {
            tableView.scrollToRow(at: IndexPath(row: row, section: 0), at: .middle, animated: false)
        }
    }

    override func tableView(_ tableView: UITableView, numberOfRowsInSection section: Int) -> Int {
        titles.count
    }

    override func tableView(_ tableView: UITableView, cellForRowAt indexPath: IndexPath) -> UITableViewCell {
        let cell = tableView.dequeueReusableCell(withIdentifier: "toc", for: indexPath)
        let actualIdx = reversedOrder ? (titles.count - 1 - indexPath.row) : indexPath.row
        let isCurrent = actualIdx == currentIndex
        let colors = Theme.readerColors(for: paperTheme)

        cell.backgroundColor = .clear
        var content = cell.defaultContentConfiguration()
        content.text = titles[actualIdx]
        content.textProperties.font = isCurrent ? .systemFont(ofSize: 15, weight: .semibold) : .systemFont(ofSize: 15, weight: .regular)
        content.textProperties.color = isCurrent ? accent : colors.ink
        if isCurrent {
            content.secondaryText = "当前阅读"
            content.secondaryTextProperties.color = accent
            content.secondaryTextProperties.font = Theme.Font.meta()
        }
        cell.contentConfiguration = content
        return cell
    }

    override func tableView(_ tableView: UITableView, didSelectRowAt indexPath: IndexPath) {
        tableView.deselectRow(at: indexPath, animated: true)
        let actualIdx = reversedOrder ? (titles.count - 1 - indexPath.row) : indexPath.row
        dismiss(animated: true) { [onSelect] in
            onSelect(actualIdx)
        }
    }

    @objc private func didTapReverse() {
        reversedOrder.toggle()
        navigationItem.rightBarButtonItem?.title = reversedOrder ? "正序" : "倒序"
        tableView.reloadData()
    }
}

// MARK: - Pagination

/// Which page of a chapter to show once it is laid out.
enum PageTarget {
    case first
    case last
    /// The page body paragraph `n` starts on (a resume point, the paragraph being read).
    case paragraph(Int)
    /// The page holding character `n` (keeps the place across a relayout).
    case character(Int)
}

/// How a page turn animates: which way, and along which axis the finger went.
struct PageTurn {
    let forward: Bool
    let vertical: Bool
}

/// A chapter's text laid out into pages of one size. Every page shares one layout manager, so
/// each page starts on exactly the character the one before it stopped at.
@MainActor
final class ChapterPages {
    private let storage: NSTextStorage
    private let layout = NSLayoutManager()
    private var containers: [NSTextContainer] = []
    private var views: [Int: UITextView] = [:]
    private let paragraphStarts: [Int]
    private let background: UIColor

    init(text: NSAttributedString, paragraphStarts: [Int], pageSize: CGSize, background: UIColor) {
        storage = NSTextStorage(attributedString: text)
        self.paragraphStarts = paragraphStarts
        self.background = background
        storage.addLayoutManager(layout)
        // One container per page until the text runs out (or a page cannot fit a line).
        while true {
            let container = NSTextContainer(size: pageSize)
            container.lineFragmentPadding = 0
            layout.addTextContainer(container)
            containers.append(container)
            let glyphs = layout.glyphRange(for: container)
            if glyphs.length == 0 || NSMaxRange(glyphs) >= layout.numberOfGlyphs { break }
        }
    }

    var count: Int { containers.count }

    func characterRange(of page: Int) -> NSRange {
        layout.characterRange(forGlyphRange: layout.glyphRange(for: containers[page]), actualGlyphRange: nil)
    }

    func index(for target: PageTarget) -> Int {
        switch target {
        case .first: return 0
        case .last: return count - 1
        case .paragraph(let n):
            return paragraphStarts.indices.contains(n) ? page(containing: paragraphStarts[n]) : 0
        case .character(let n): return page(containing: n)
        }
    }

    func paragraph(containing character: Int) -> Int {
        paragraphStarts.lastIndex { $0 <= character } ?? 0
    }

    /// The page's text view, made on first use; it draws its slice of the shared layout.
    func view(for page: Int) -> UITextView {
        if let made = views[page] { return made }
        let view = UITextView(frame: CGRect(origin: .zero, size: containers[page].size), textContainer: containers[page])
        view.isEditable = false
        view.isSelectable = false
        view.isScrollEnabled = false
        view.isUserInteractionEnabled = false
        view.textContainerInset = .zero
        view.backgroundColor = background
        views[page] = view
        return view
    }

    func highlight(paragraph: Int?, color: UIColor) {
        storage.beginEditing()
        storage.removeAttribute(.backgroundColor, range: NSRange(location: 0, length: storage.length))
        if let paragraph, paragraphStarts.indices.contains(paragraph) {
            let start = paragraphStarts[paragraph]
            let end = paragraphStarts.indices.contains(paragraph + 1) ? paragraphStarts[paragraph + 1] - 1 : storage.length
            storage.addAttribute(.backgroundColor, value: color, range: NSRange(location: start, length: max(0, end - start)))
        }
        storage.endEditing()
    }

    private func page(containing character: Int) -> Int {
        guard storage.length > 0 else { return 0 }
        let glyph = layout.glyphIndexForCharacter(at: min(max(0, character), storage.length - 1))
        guard let container = layout.textContainer(forGlyphAt: glyph, effectiveRange: nil) else { return count - 1 }
        return containers.firstIndex { $0 === container } ?? 0
    }
}
