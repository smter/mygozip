#!/usr/bin/env python3
"""Publish SFX build outputs from the private run dir into the fresh work dir.

The publish phase is directory-fd based: the work dir and the private run dir
are opened with O_DIRECTORY|O_NOFOLLOW and their recorded dev:ino identity is
verified. Publish parents (templates, modules, bin) must be absent; any
pre-existing entry (symlink, file or directory) is refused and left untouched.
Directories and files are created relative to the work dirfd with O_NOFOLLOW /
O_CREAT|O_EXCL (never overwritten). Each created object (dev:ino) is journaled
in the run dir. Cleanup removes only journaled regular files whose on-disk
identity still matches and rmdirs journaled directories only when empty; it
never recurses and never deletes unknown or replaced entries.

This is not a sandbox and does not claim universal same-UID race immunity for
build-phase writes inside the private run dir; it makes every testable
pre-publish plant of the publish parents/targets fail closed with zero writes
or deletes outside the work/run dirs.
"""
import argparse
import hashlib
import json
import os
import stat
import sys

JOURNAL = 'publish-journal.jsonl'


class PublishError(Exception):
    pass


def parse_id(text):
    try:
        d, i = text.split(':', 1)
        return int(d), int(i)
    except Exception:
        raise PublishError('invalid identity %r (want DEV:INO)' % text)


def open_dir(path, what):
    try:
        return os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    except OSError as exc:
        raise PublishError('%s is not an accessible non-symlink directory (%s): %s' % (what, exc.strerror, path))


def open_dir_at(parent_fd, name, what):
    try:
        return os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent_fd)
    except OSError as exc:
        raise PublishError('%s is not a non-symlink directory (%s): %s' % (what, exc.strerror, name))


def check_identity(fd, want, what):
    st = os.fstat(fd)
    got = (st.st_dev, st.st_ino)
    if got != want:
        raise PublishError('%s identity changed (expected %d:%d, got %d:%d); refusing to continue' % (what, want[0], want[1], got[0], got[1]))


def list_regular_files(fd, prefix):
    names = []
    for name in sorted(os.listdir(fd)):
        st = os.stat(name, dir_fd=fd, follow_symlinks=False)
        if not stat.S_ISREG(st.st_mode):
            raise PublishError('source %s%s is not a regular file' % (prefix, name))
        names.append(name)
    return names


def resolve_parent(wfd, rel):
    parts = rel.split('/')
    if not parts or any(p in ('', '.', '..') for p in parts):
        raise PublishError('invalid journal path %r' % rel)
    fd = wfd
    opened = []
    try:
        for part in parts[:-1]:
            fd = open_dir_at(fd, part, 'parent of ' + rel)
            opened.append(fd)
    except PublishError:
        for x in opened:
            os.close(x)
        raise
    return fd, parts[-1], opened


def remove_entries(wfd, entries):
    removed_files = 0
    removed_dirs = 0
    kept = 0
    files = [e for e in entries if e.get('kind') == 'file']
    dirs = [e for e in entries if e.get('kind') == 'dir']
    for entry in reversed(files):
        try:
            pfd, name, opened = resolve_parent(wfd, entry['rel'])
        except Exception:
            kept += 1
            continue
        try:
            try:
                st = os.stat(name, dir_fd=pfd, follow_symlinks=False)
            except FileNotFoundError:
                continue
            if (stat.S_ISREG(st.st_mode) and st.st_dev == entry.get('dev')
                    and st.st_ino == entry.get('ino')):
                os.unlink(name, dir_fd=pfd)
                removed_files += 1
            else:
                kept += 1
        except OSError:
            kept += 1
        finally:
            for fd in opened:
                os.close(fd)
    for entry in reversed(dirs):
        try:
            pfd, name, opened = resolve_parent(wfd, entry['rel'])
        except Exception:
            kept += 1
            continue
        try:
            try:
                st = os.stat(name, dir_fd=pfd, follow_symlinks=False)
            except FileNotFoundError:
                continue
            if (stat.S_ISDIR(st.st_mode) and st.st_dev == entry.get('dev')
                    and st.st_ino == entry.get('ino')):
                try:
                    os.rmdir(name, dir_fd=pfd)
                    removed_dirs += 1
                except OSError:
                    kept += 1
            else:
                kept += 1
        finally:
            for fd in opened:
                os.close(fd)
    return removed_files, removed_dirs, kept


def verify_published(work, wid, wfd, created):
    """Re-check the work path, created dirs and created files through dirfds.

    This catches mid-publish renames/symlinks/leaf replacements that happen
    after the initial preflight; the caller rolls back only identity-matched
    own objects and keeps unknown/replaced entries.
    """
    try:
        lst = os.lstat(work)
    except FileNotFoundError:
        raise PublishError('post-publish verification failed: work dir path disappeared')
    if not stat.S_ISDIR(lst.st_mode) or (lst.st_dev, lst.st_ino) != wid:
        raise PublishError('post-publish verification failed: work dir path identity changed or is not a directory')
    for name in ('templates', 'modules', 'bin'):
        try:
            st = os.stat(name, dir_fd=wfd, follow_symlinks=False)
        except FileNotFoundError:
            raise PublishError('post-publish verification failed: work/%s disappeared' % name)
        rec = next((e for e in created if e['kind'] == 'dir' and e['rel'] == name), None)
        if not stat.S_ISDIR(st.st_mode) or rec is None or (st.st_dev, st.st_ino) != (rec['dev'], rec['ino']):
            raise PublishError('post-publish verification failed: work/%s identity changed' % name)
    for entry in created:
        try:
            pfd, name, opened = resolve_parent(wfd, entry['rel'])
        except Exception:
            raise PublishError('post-publish verification failed: parent of %s changed' % entry['rel'])
        try:
            try:
                st = os.stat(name, dir_fd=pfd, follow_symlinks=False)
            except FileNotFoundError:
                raise PublishError('post-publish verification failed: %s disappeared' % entry['rel'])
            if entry['kind'] == 'dir':
                ok = stat.S_ISDIR(st.st_mode)
            else:
                ok = stat.S_ISREG(st.st_mode)
            if not ok or (st.st_dev, st.st_ino) != (entry['dev'], entry['ino']):
                raise PublishError('post-publish verification failed: %s identity changed' % entry['rel'])
        finally:
            for fd in opened:
                os.close(fd)


def cmd_publish(args):
    work = os.path.abspath(args.work)
    run = os.path.abspath(args.run)
    wid = parse_id(args.work_id)
    rid = parse_id(args.run_id)
    archs = args.archs.split()
    if not archs:
        raise PublishError('--archs is empty')
    if os.path.dirname(run.rstrip('/')) != work.rstrip('/'):
        raise PublishError('run dir is not directly inside the work dir')
    wfd = rfd = None
    created = []
    jfile = None
    try:
        wfd = open_dir(work, 'work dir')
        check_identity(wfd, wid, 'work dir')
        rfd = open_dir(run, 'run dir')
        check_identity(rfd, rid, 'run dir')

        outfd = open_dir_at(rfd, 'out', 'run/out')
        out_files = list_regular_files(outfd, 'out/')
        modfd = open_dir_at(rfd, 'modules', 'run/modules')
        arch_fds = {}
        for arch in archs:
            arch_fds[arch] = open_dir_at(modfd, arch, 'run/modules/' + arch)
        binfd = open_dir_at(rfd, 'bin', 'run/bin')
        st = os.stat('assemble-sfx', dir_fd=binfd, follow_symlinks=False)
        if not stat.S_ISREG(st.st_mode):
            raise PublishError('source bin/assemble-sfx is not a regular file')

        # Preflight: the stable publish parents must be absent. Any pre-existing
        # entry (symlink, file or directory) is refused and left untouched.
        for name in ('templates', 'modules', 'bin'):
            try:
                st = os.stat(name, dir_fd=wfd, follow_symlinks=False)
            except FileNotFoundError:
                continue
            kind = 'symlink' if stat.S_ISLNK(st.st_mode) else ('dir' if stat.S_ISDIR(st.st_mode) else 'file')
            raise PublishError('refusing to publish: work/%s already exists (%s, not created by this run); leaving it untouched' % (name, kind))

        try:
            jfd = os.open(args.journal, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=rfd)
        except OSError as exc:
            raise PublishError('cannot create publish journal %s (%s)' % (args.journal, exc.strerror))
        jfile = os.fdopen(jfd, 'w')

        def journal(entry):
            jfile.write(json.dumps(entry, sort_keys=True) + '\n')
            jfile.flush()

        def make_dir(parent_fd, name, rel):
            try:
                os.mkdir(name, 0o755, dir_fd=parent_fd)
            except OSError as exc:
                raise PublishError('refusing to publish: cannot create directory %s (%s); leaving existing entries untouched' % (rel, exc.strerror))
            dfd = open_dir_at(parent_fd, name, 'publish dir ' + rel)
            st = os.fstat(dfd)
            entry = {'kind': 'dir', 'rel': rel, 'dev': st.st_dev, 'ino': st.st_ino}
            journal(entry)
            created.append(entry)
            return dfd

        def make_file(src_parent_fd, src_name, dst_parent_fd, dst_name, rel, mode):
            try:
                sfd = os.open(src_name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=src_parent_fd)
            except OSError as exc:
                raise PublishError('cannot open source %s (%s)' % (rel, exc.strerror))
            try:
                st_src = os.fstat(sfd)
                if not stat.S_ISREG(st_src.st_mode):
                    raise PublishError('source %s is not a regular file' % rel)
                try:
                    dfd = os.open(dst_name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, mode, dir_fd=dst_parent_fd)
                except OSError as exc:
                    raise PublishError('refusing to publish: target %s already exists or cannot be created exclusively (%s); leaving it untouched' % (rel, exc.strerror))
                st0 = os.fstat(dfd)
                pending = {'kind': 'file', 'rel': rel, 'dev': st0.st_dev, 'ino': st0.st_ino}
                created.append(pending)
                digest = hashlib.sha256()
                size = 0
                try:
                    while True:
                        chunk = os.read(sfd, 1 << 20)
                        if not chunk:
                            break
                        digest.update(chunk)
                        size += len(chunk)
                        view = chunk
                        while view:
                            n = os.write(dfd, view)
                            view = view[n:]
                    st1 = os.fstat(dfd)
                finally:
                    os.close(dfd)
                entry = {'kind': 'file', 'rel': rel, 'dev': st1.st_dev, 'ino': st1.st_ino, 'size': size, 'sha256': digest.hexdigest()}
                pending.update(entry)
                journal(entry)
            finally:
                os.close(sfd)

        def publish_tree(src_fd, dst_fd, rel):
            for name in sorted(os.listdir(src_fd)):
                st = os.stat(name, dir_fd=src_fd, follow_symlinks=False)
                child_rel = rel + '/' + name
                if stat.S_ISDIR(st.st_mode):
                    sfd = open_dir_at(src_fd, name, 'source ' + child_rel)
                    try:
                        dfd = make_dir(dst_fd, name, child_rel)
                        try:
                            publish_tree(sfd, dfd, child_rel)
                        finally:
                            os.close(dfd)
                    finally:
                        os.close(sfd)
                elif stat.S_ISREG(st.st_mode):
                    make_file(src_fd, name, dst_fd, name, child_rel, 0o644)
                else:
                    raise PublishError('source %s is not a regular file or directory' % child_rel)

        tfd = make_dir(wfd, 'templates', 'templates')
        try:
            for name in out_files:
                make_file(outfd, name, tfd, name, 'templates/' + name, 0o644)
        finally:
            os.close(tfd)
        mfd = make_dir(wfd, 'modules', 'modules')
        try:
            for arch in archs:
                d_afd = make_dir(mfd, arch, 'modules/' + arch)
                try:
                    publish_tree(arch_fds[arch], d_afd, 'modules/' + arch)
                finally:
                    os.close(d_afd)
        finally:
            os.close(mfd)
        bfd = make_dir(wfd, 'bin', 'bin')
        try:
            make_file(binfd, 'assemble-sfx', bfd, 'assemble-sfx', 'bin/assemble-sfx', 0o755)
        finally:
            os.close(bfd)

        verify_published(work, wid, wfd, created)
        jfile.close()
        jfile = None
        nfiles = sum(1 for e in created if e['kind'] == 'file')
        ndirs = sum(1 for e in created if e['kind'] == 'dir')
        print('publish: %d files, %d dirs published under %s' % (nfiles, ndirs, work))
        return 0
    except (PublishError, OSError) as exc:
        sys.stderr.write('publish-sfx: %s\n' % exc)
        if wfd is not None and created:
            try:
                rf, rd, kept = remove_entries(wfd, created)
                sys.stderr.write('publish-sfx: rollback removed %d files, %d dirs; kept %d unknown/replaced entries\n' % (rf, rd, kept))
            except Exception as exc2:
                sys.stderr.write('publish-sfx: rollback skipped (%s)\n' % exc2)
        return 2
    finally:
        if jfile is not None:
            try:
                jfile.close()
            except Exception:
                pass
        for fd in (wfd, rfd):
            if fd is not None:
                try:
                    os.close(fd)
                except Exception:
                    pass


def cmd_cleanup(args):
    work = os.path.abspath(args.work)
    run = os.path.abspath(args.run)
    wid = parse_id(args.work_id)
    rid = parse_id(args.run_id)
    try:
        wfd = open_dir(work, 'work dir')
    except PublishError as exc:
        print('cleanup: %s; nothing removed' % exc)
        return 0
    try:
        check_identity(wfd, wid, 'work dir')
    except PublishError as exc:
        print('cleanup: %s; nothing removed' % exc)
        return 0
    try:
        rfd = open_dir(run, 'run dir')
        check_identity(rfd, rid, 'run dir')
    except PublishError as exc:
        print('cleanup: %s; nothing removed' % exc)
        return 0
    try:
        jfd = os.open(args.journal, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=rfd)
    except OSError:
        print('cleanup: no publish journal; nothing removed')
        return 0
    entries = []
    with os.fdopen(jfd, 'r') as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                entry = json.loads(line)
            except Exception:
                continue
            if entry.get('kind') in ('file', 'dir'):
                entries.append(entry)
    rf, rd, kept = remove_entries(wfd, entries)
    print('cleanup: removed %d files, %d dirs; kept %d unknown/replaced entries' % (rf, rd, kept))
    return 0


def main(argv):
    parser = argparse.ArgumentParser(description='dirfd-based SFX publish/cleanup helper')
    sub = parser.add_subparsers(dest='mode', required=True)
    for mode in ('publish', 'cleanup'):
        p = sub.add_parser(mode)
        p.add_argument('--work', required=True)
        p.add_argument('--work-id', required=True)
        p.add_argument('--run', required=True)
        p.add_argument('--run-id', required=True)
        p.add_argument('--journal', default=JOURNAL)
        if mode == 'publish':
            p.add_argument('--archs', required=True)
    args = parser.parse_args(argv)
    if '/' in args.journal or args.journal in ('', '.', '..'):
        sys.stderr.write('publish-sfx: --journal must be a simple file name\n')
        return 2
    try:
        if args.mode == 'publish':
            return cmd_publish(args)
        return cmd_cleanup(args)
    except PublishError as exc:
        sys.stderr.write('publish-sfx: %s\n' % exc)
        return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
