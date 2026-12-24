(() => {
  'use strict';

  const doc = document.documentElement;
  doc.classList.add('anim');

  const reduceMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  const finePointer = window.matchMedia('(hover: hover) and (pointer: fine)').matches;

  /* 滚动条进度、顶栏状态、导航高亮 */
  const progress = document.getElementById('scrollProgress');
  const header = document.getElementById('top');
  const toTop = document.getElementById('toTop');
  const navLinks = Array.from(document.querySelectorAll('.nav-link[data-nav]'));
  const navSections = navLinks
    .map((link) => document.getElementById(link.dataset.nav))
    .filter(Boolean);

  let scrollTicking = false;

  function updateScrollUi() {
    scrollTicking = false;
    const y = window.scrollY || window.pageYOffset || 0;
    const max = document.documentElement.scrollHeight - window.innerHeight;
    if (progress) {
      progress.style.width = max > 0 ? `${Math.min(100, (y / max) * 100)}%` : '0%';
    }
    if (header) header.classList.toggle('scrolled', y > 16);
    if (toTop) toTop.classList.toggle('show', y > 680);

    if (navSections.length) {
      let current = '';
      const probe = y + 150;
      for (const section of navSections) {
        const top = section.getBoundingClientRect().top + y;
        const bottom = top + section.offsetHeight;
        if (probe >= top && probe < bottom) {
          current = section.id;
          break;
        }
      }
      navLinks.forEach((link) => {
        const active = link.dataset.nav === current;
        link.classList.toggle('active', active);
        if (active) link.setAttribute('aria-current', 'location');
        else link.removeAttribute('aria-current');
      });
    }
  }

  function requestScrollUi() {
    if (scrollTicking) return;
    scrollTicking = true;
    window.requestAnimationFrame(updateScrollUi);
  }

  window.addEventListener('scroll', requestScrollUi, { passive: true });
  window.addEventListener('resize', requestScrollUi, { passive: true });
  updateScrollUi();

  if (toTop) {
    toTop.addEventListener('click', () => {
      window.scrollTo({ top: 0, behavior: reduceMotion ? 'auto' : 'smooth' });
    });
  }

  /* 网格内按列错峰入场 */
  document.querySelectorAll('[data-stagger]').forEach((group) => {
    const children = Array.from(group.children);
    const columns = getComputedStyle(group).gridTemplateColumns.split(' ').filter(Boolean).length || 1;
    children.forEach((child, i) => {
      child.style.setProperty('--d', `${(i % columns) * 75}ms`);
    });
  });

  /* 滚动 reveal */
  const revealEls = document.querySelectorAll('.reveal');
  if ('IntersectionObserver' in window && !reduceMotion) {
    const revealObserver = new IntersectionObserver((entries, observer) => {
      entries.forEach((entry) => {
        if (!entry.isIntersecting) return;
        entry.target.classList.add('in-view');
        observer.unobserve(entry.target);
      });
    }, { threshold: 0.12, rootMargin: '0px 0px -7% 0px' });

    revealEls.forEach((el) => revealObserver.observe(el));
  } else {
    revealEls.forEach((el) => el.classList.add('in-view'));
  }

  /* 数字滚动 */
  const statsBlock = document.querySelector('.stats');
  const counters = Array.from(document.querySelectorAll('.stat-num[data-count]'));

  function runCounters() {
    counters.forEach((el) => {
      const target = Number(el.dataset.count) || 0;
      if (reduceMotion || target === 0) {
        el.textContent = String(target);
        return;
      }
      const duration = 1100;
      let start = 0;
      el.textContent = '0';
      function tick(now) {
        if (!start) start = now;
        const p = Math.min(1, (now - start) / duration);
        const eased = 1 - Math.pow(1 - p, 3);
        el.textContent = String(Math.round(target * eased));
        if (p < 1) window.requestAnimationFrame(tick);
      }
      window.requestAnimationFrame(tick);
    });
  }

  if (statsBlock && counters.length) {
    if ('IntersectionObserver' in window && !reduceMotion) {
      const statsObserver = new IntersectionObserver((entries, observer) => {
        if (!entries.some((entry) => entry.isIntersecting)) return;
        runCounters();
        observer.disconnect();
      }, { threshold: 0.35 });
      statsObserver.observe(statsBlock);
    } else {
      runCounters();
    }
  }

  /* 卡片指针高光 */
  if (finePointer && !reduceMotion) {
    const spotSelector = '.card, .platform-card, .thanks-card';
    let spotEl = null;
    let spotX = 0;
    let spotY = 0;
    let spotRaf = 0;

    const applySpot = () => {
      spotRaf = 0;
      if (!spotEl) return;
      const rect = spotEl.getBoundingClientRect();
      spotEl.style.setProperty('--mx', `${spotX - rect.left}px`);
      spotEl.style.setProperty('--my', `${spotY - rect.top}px`);
    };

    document.addEventListener('pointermove', (event) => {
      const target = event.target instanceof Element ? event.target.closest(spotSelector) : null;
      spotEl = target;
      if (!target) return;
      spotX = event.clientX;
      spotY = event.clientY;
      if (!spotRaf) spotRaf = window.requestAnimationFrame(applySpot);
    }, { passive: true });
  }

  /* Hero 截图跟随指针轻微倾斜 + 高光移动 */
  const heroStage = document.getElementById('heroStage');
  const heroShot = document.getElementById('heroShot');
  if (heroStage && heroShot && finePointer && !reduceMotion) {
    heroStage.addEventListener('pointermove', (event) => {
      const rect = heroStage.getBoundingClientRect();
      const x = (event.clientX - rect.left) / rect.width - 0.5;
      const y = (event.clientY - rect.top) / rect.height - 0.5;
      heroShot.style.setProperty('--ry', `${(x * 3.6).toFixed(2)}deg`);
      heroShot.style.setProperty('--rx', `${(-y * 2.6).toFixed(2)}deg`);
      heroShot.style.setProperty('--gx', `${(x * 100 + 50).toFixed(1)}%`);
    }, { passive: true });

    heroStage.addEventListener('pointerleave', () => {
      heroShot.style.setProperty('--ry', '0deg');
      heroShot.style.setProperty('--rx', '0deg');
      heroShot.style.setProperty('--gx', '50%');
    });
  }

  /* 截图大图预览 */
  const lightbox = document.getElementById('lightbox');
  const lbImg = document.getElementById('lbImg');
  const lbCaption = document.getElementById('lbCaption');
  const lbCount = document.getElementById('lbCount');
  const triggers = Array.from(document.querySelectorAll('.shot-btn'));

  if (lightbox && lbImg && triggers.length) {
    let current = 0;
    let lastFocus = null;

    const renderLightbox = (index) => {
      current = (index + triggers.length) % triggers.length;
      const button = triggers[current];
      const img = button.querySelector('img');
      lbImg.src = button.dataset.full || (img ? img.src : '');
      lbImg.alt = img ? img.alt : '';
      if (lbCaption) lbCaption.textContent = button.dataset.caption || '';
      if (lbCount) lbCount.textContent = `${current + 1} / ${triggers.length}`;
    };

    const closeLightbox = () => {
      lightbox.classList.remove('open');
      lightbox.setAttribute('aria-hidden', 'true');
      document.body.style.overflow = '';
      if (lastFocus && typeof lastFocus.focus === 'function') lastFocus.focus();
    };

    const openLightbox = (index) => {
      lastFocus = document.activeElement;
      renderLightbox(index);
      lightbox.classList.add('open');
      lightbox.setAttribute('aria-hidden', 'false');
      document.body.style.overflow = 'hidden';
      const closeButton = lightbox.querySelector('.lb-close');
      if (closeButton) closeButton.focus();
    };

    triggers.forEach((button, index) => {
      button.addEventListener('click', () => openLightbox(index));
    });

    lightbox.addEventListener('click', (event) => {
      if (event.target instanceof Element && event.target.closest('[data-close]')) {
        closeLightbox();
      }
    });

    const prev = lightbox.querySelector('.lb-prev');
    const next = lightbox.querySelector('.lb-next');
    if (prev) prev.addEventListener('click', () => renderLightbox(current - 1));
    if (next) next.addEventListener('click', () => renderLightbox(current + 1));

    document.addEventListener('keydown', (event) => {
      if (!lightbox.classList.contains('open')) return;
      if (event.key === 'Escape') {
        closeLightbox();
      } else if (event.key === 'ArrowLeft') {
        renderLightbox(current - 1);
      } else if (event.key === 'ArrowRight') {
        renderLightbox(current + 1);
      } else if (event.key === 'Tab') {
        const focusables = Array.from(lightbox.querySelectorAll('button'));
        if (!focusables.length) return;
        const first = focusables[0];
        const last = focusables[focusables.length - 1];
        if (event.shiftKey && document.activeElement === first) {
          event.preventDefault();
          last.focus();
        } else if (!event.shiftKey && document.activeElement === last) {
          event.preventDefault();
          first.focus();
        }
      }
    });
  }
/* 互传示例：场景切换、自动播放与重播 */
  const transferBoard = document.getElementById('transferBoard');
  if (transferBoard) {
    const modeButtons = Array.from(transferBoard.querySelectorAll('.transfer-mode'));
    const scenes = Array.from(transferBoard.querySelectorAll('.td-scene'));
    const transferCaption = document.getElementById('transferCaption');
    const transferStatus = document.getElementById('transferStatusText');
    const replayButton = document.getElementById('transferReplay');
    let activeMode = 'pc2phone';

    const activateTransfer = (mode, animate) => {
      const target = scenes.find((scene) => scene.dataset.scene === mode);
      if (!target) return;
      activeMode = mode;

      modeButtons.forEach((button) => {
        const on = button.dataset.mode === mode;
        button.classList.toggle('is-active', on);
        button.setAttribute('aria-selected', on ? 'true' : 'false');
        button.tabIndex = on ? 0 : -1;
      });

      if (transferStatus) transferStatus.textContent = target.dataset.status || '';
      if (transferCaption) transferCaption.textContent = target.dataset.caption || '';

      transferBoard.classList.remove('is-playing');
      scenes.forEach((scene) => scene.classList.remove('is-active'));
      void transferBoard.offsetWidth;
      target.classList.add('is-active');
      if (animate && !reduceMotion) transferBoard.classList.add('is-playing');
    };

    modeButtons.forEach((button, index) => {
      button.tabIndex = button.classList.contains('is-active') ? 0 : -1;
      button.addEventListener('click', () => activateTransfer(button.dataset.mode, true));
      button.addEventListener('keydown', (event) => {
        if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
        event.preventDefault();
        const step = event.key === 'ArrowRight' ? 1 : -1;
        const next = modeButtons[(index + step + modeButtons.length) % modeButtons.length];
        next.focus();
        activateTransfer(next.dataset.mode, true);
      });
    });

    if (replayButton) {
      replayButton.addEventListener('click', () => activateTransfer(activeMode, true));
    }

    if (!reduceMotion && 'IntersectionObserver' in window) {
      const transferObserver = new IntersectionObserver((entries, observer) => {
        if (!entries.some((entry) => entry.isIntersecting)) return;
        activateTransfer(activeMode, true);
        observer.disconnect();
      }, { threshold: 0.28 });
      transferObserver.observe(transferBoard);
    }
  }
})();