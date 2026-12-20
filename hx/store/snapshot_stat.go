package store

func (sn *Snapshot) Stat(id FileID, key []byte) (Info, error) {
	if err := sn.usable(); err != nil {
		return Info{}, err
	}
	s := sn.s
	hf, err := s.fileOf(id)
	if err != nil {
		return Info{}, err
	}
	if err := hf.acquire(s, s.cur.Load().round); err != nil {
		return Info{}, err
	}
	defer hf.releaseRead()
	e, _, ok := sn.entry(hf, key)
	if !ok {
		return Info{}, ErrNotFound
	}
	return e.info(), nil
}
