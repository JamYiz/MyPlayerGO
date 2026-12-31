package service

import (
	"context"
	"log"
	"slices"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
)

type bgmWriteGuard func() (string, error)

func (a *AppAPI) bgmGuard(dir string, acc bgmAccount, fromServer bool) bgmWriteGuard {
	return func() (string, error) {
		if a.bgmDir() != dir {
			return "", errBgmAborted
		}
		nowAcc, ok := readBgm(dir)
		if !ok {
			return "", errBgmLost
		}
		if nowAcc.User != acc.User || nowAcc.Token != acc.Token {
			return "", errBgmAborted
		}
		if fromServer && nowAcc.NoServers {
			return "", errBgmAborted
		}
		return nowAcc.Token, nil
	}
}

type bgmSendResult struct {
	written   int
	already   int
	unmatched int
	conflict  int
	finalKind int
}

// send makes one change. The subject has to be in the collection before its
// episodes can be marked, and is finished with its last one. allowWrite is
// re-checked before every remote write.
func (b *bgmService) send(ctx context.Context, acc bgmAccount, c bgmChange, allowWrite bgmWriteGuard) (bgmSendResult, error) {
	var res bgmSendResult
	if len(c.Refs) == 0 {
		return res, nil
	}
	guard := func() (string, error) {
		if allowWrite == nil {
			return acc.Token, nil
		}
		return allowWrite()
	}
	subject := c.Refs[0].Subject
	if subject <= 0 {
		res.unmatched = len(c.Refs)
		return res, nil
	}
	if c.Refs[0].isFilm() {
		col, err := b.cl.Collection(ctx, acc.Token, acc.User, subject)
		if err != nil {
			return res, err
		}
		res.finalKind = col.Kind
		if !c.On || col.Kind == bangumi.Done {
			res.already = 1
			return res, nil
		}
		tok, err := guard()
		if err != nil {
			return res, err
		}
		if err := b.cl.SetCollection(ctx, tok, subject, bangumi.Done); err != nil {
			return res, err
		}
		res.written = 1
		res.finalKind = bangumi.Done
		return res, nil
	}
	var validRefs []bgmRef
	for _, r := range c.Refs {
		if !r.valid() || r.isFilm() || r.Subject != subject {
			if r.Subject != subject && r.Subject > 0 {
				res.conflict++
			} else {
				res.unmatched++
			}
			continue
		}
		validRefs = append(validRefs, r)
	}
	if len(validRefs) == 0 {
		return res, nil
	}
	col, err := b.cl.Collection(ctx, acc.Token, acc.User, subject)
	if err != nil {
		return res, err
	}
	res.finalKind = col.Kind
	if !c.On && (col.Kind == 0 || col.Kind == bangumi.Done) {
		res.already = len(validRefs)
		return res, nil
	}
	eps, err := b.cl.Episodes(ctx, acc.Token, subject, col.Kind != 0)
	if err != nil {
		return res, err
	}
	var ids []int
	picked := map[int]bool{}
	for _, r := range validRefs {
		i, conflict := r.findEpisode(eps)
		if i < 0 {
			if conflict {
				res.conflict++
				log.Printf("bangumi: send source=%s subject=%d ep=%d ep_id=%d result=conflict", bgmSource(c.Source), subject, r.Ep, r.EpisodeID)
			} else {
				res.unmatched++
				log.Printf("bangumi: send source=%s subject=%d ep=%d ep_id=%d result=unmatched", bgmSource(c.Source), subject, r.Ep, r.EpisodeID)
			}
			continue
		}
		if eps[i].Seen == c.On {
			res.already++
			continue
		}
		if !picked[eps[i].ID] {
			picked[eps[i].ID] = true
			ids = append(ids, eps[i].ID)
			eps[i].Seen = c.On
		}
	}
	if len(ids) == 0 {
		return res, nil
	}
	if c.On && col.Kind != bangumi.Doing && col.Kind != bangumi.Done {
		tok, err := guard()
		if err != nil {
			return res, err
		}
		if err := b.cl.SetCollection(ctx, tok, subject, bangumi.Doing); err != nil {
			return res, err
		}
		col.Kind = bangumi.Doing
	}
	tok, err := guard()
	if err != nil {
		return res, err
	}
	if err := b.cl.SetEpisodes(ctx, tok, subject, ids, c.On); err != nil {
		return res, err
	}
	res.written = len(ids)
	res.finalKind = col.Kind
	if c.On && col.Kind != bangumi.Done && len(eps) > 0 && !slices.ContainsFunc(eps, func(e bangumi.Episode) bool { return !e.Seen }) {
		tok, err := guard()
		if err != nil {
			return res, err
		}
		if err := b.cl.SetCollection(ctx, tok, subject, bangumi.Done); err != nil {
			return res, err
		}
		res.finalKind = bangumi.Done
	}
	return res, nil
}
