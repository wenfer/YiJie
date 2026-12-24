package mediautil

import (
	"reflect"
	"testing"
)

func TestParseFilename200DistinctSamples(t *testing.T) {
	type sample struct {
		path    string
		typ     string
		title   string
		year    int
		season  int
		episode int
		ambig   bool
	}

	cases := []sample{
		// 100 distinct movies (varied languages, release groups, HDR/DV/REMUX/strm tags)
		{path: "/movies/Inception.2010.1080p.BluRay.x264.mkv", typ: "Movie", title: "Inception", year: 2010},
		{path: "/movies/The.Matrix.1999.2160p.UHD.BluRay.REMUX.HEVC.mkv", typ: "Movie", title: "The Matrix", year: 1999},
		{path: "/movies/Interstellar.2014.IMAX.2160p.WEB-DL.H265.mp4", typ: "Movie", title: "Interstellar", year: 2014},
		{path: "/movies/Oppenheimer.2023.2160p.UHD.BluRay.DV.HDR10+.mkv", typ: "Movie", title: "Oppenheimer", year: 2023},
		{path: "/movies/Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.H265.mkv", typ: "Movie", title: "Dune Part Two", year: 2024},
		{path: "/movies/Parasite.2019.KOREAN.1080p.BluRay.x265.mp4", typ: "Movie", title: "Parasite", year: 2019},
		{path: "/movies/Spirited.Away.2001.1080p.BluRay.FLAC.mkv", typ: "Movie", title: "Spirited Away", year: 2001},
		{path: "/movies/The.Dark.Knight.2008.2160p.UHD.BluRay.mkv", typ: "Movie", title: "The Dark Knight", year: 2008},
		{path: "/movies/Blade.Runner.2049.2017.2160p.REMUX.mkv", typ: "Movie", title: "Blade Runner 2049", year: 2017},
		{path: "/movies/Everything.Everywhere.All.at.Once.2022.1080p.WEB-DL.mp4", typ: "Movie", title: "Everything Everywhere All at Once", year: 2022},
		{path: "/movies/流浪地球2.2023.2160p.WEB-DL.H265.mp4", typ: "Movie", title: "流浪地球2", year: 2023},
		{path: "/movies/让子弹飞 (2010) 1080p BluRay.mkv", typ: "Movie", title: "让子弹飞", year: 2010},
		{path: "/movies/肖申克的救赎.1994.BluRay.1080p.mkv", typ: "Movie", title: "肖申克的救赎", year: 1994},
		{path: "/movies/霸王别姬.1993.1080p.BluRay.FLAC.mkv", typ: "Movie", title: "霸王别姬", year: 1993},
		{path: "/movies/无间道.2002.2160p.4K.WEB-DL.mp4", typ: "Movie", title: "无间道", year: 2002},
		{path: "/movies/花样年华.2000.1080p.Criterion.BluRay.mkv", typ: "Movie", title: "花样年华", year: 2000},
		{path: "/movies/功夫.2004.1080p.BluRay.DTS.mkv", typ: "Movie", title: "功夫", year: 2004},
		{path: "/movies/重庆森林.1994.1080p.BluRay.x265.mkv", typ: "Movie", title: "重庆森林", year: 1994},
		{path: "/movies/你的名字.2016.2160p.UHD.BluRay.mkv", typ: "Movie", title: "你的名字", year: 2016},
		{path: "/movies/千与千寻.2001.1080p.BluRay.x264.mp4", typ: "Movie", title: "千与千寻", year: 2001},
		{path: "/movies/The.Godfather.1972.2160p.UHD.BluRay.mkv", typ: "Movie", title: "The Godfather", year: 1972},
		{path: "/movies/Pulp.Fiction.1994.1080p.BluRay.mkv", typ: "Movie", title: "Pulp Fiction", year: 1994},
		{path: "/movies/Fight.Club.1999.1080p.BluRay.x264.mkv", typ: "Movie", title: "Fight Club", year: 1999},
		{path: "/movies/Forrest.Gump.1994.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Forrest Gump", year: 1994},
		{path: "/movies/The.Lord.of.the.Rings.2001.1080p.BluRay.mkv", typ: "Movie", title: "The Lord of the Rings", year: 2001},
		{path: "/movies/Goodfellas.1990.2160p.BluRay.mkv", typ: "Movie", title: "Goodfellas", year: 1990},
		{path: "/movies/Se7en.1995.1080p.BluRay.x265.mkv", typ: "Movie", title: "Se7en", year: 1995},
		{path: "/movies/The.Silence.of.the.Lambs.1991.1080p.mkv", typ: "Movie", title: "The Silence of the Lambs", year: 1991},
		{path: "/movies/Saving.Private.Ryan.1998.2160p.UHD.mkv", typ: "Movie", title: "Saving Private Ryan", year: 1998},
		{path: "/movies/Schindlers.List.1993.1080p.BluRay.mkv", typ: "Movie", title: "Schindlers List", year: 1993},
		{path: "/movies/Whiplash.2014.1080p.BluRay.DTS.mkv", typ: "Movie", title: "Whiplash", year: 2014},
		{path: "/movies/La.La.Land.2016.2160p.UHD.BluRay.mkv", typ: "Movie", title: "La La Land", year: 2016},
		{path: "/movies/Mad.Max.Fury.Road.2015.2160p.UHD.mkv", typ: "Movie", title: "Mad Max Fury Road", year: 2015},
		{path: "/movies/Arrival.2016.2160p.BluRay.HEVC.mkv", typ: "Movie", title: "Arrival", year: 2016},
		{path: "/movies/Memento.2000.1080p.BluRay.x264.mkv", typ: "Movie", title: "Memento", year: 2000},
		{path: "/movies/The.Prestige.2006.2160p.UHD.BluRay.mkv", typ: "Movie", title: "The Prestige", year: 2006},
		{path: "/movies/Joker.2019.2160p.UHD.BluRay.DV.mkv", typ: "Movie", title: "Joker", year: 2019},
		{path: "/movies/1917.2019.2160p.UHD.BluRay.HDR.mkv", typ: "Movie", title: "1917", year: 2019},
		{path: "/movies/Top.Gun.Maverick.2022.2160p.WEB-DL.mkv", typ: "Movie", title: "Top Gun Maverick", year: 2022},
		{path: "/movies/Avatar.2009.2160p.WEB-DL.H265.mkv", typ: "Movie", title: "Avatar", year: 2009},
		{path: "/movies/Titanic.1997.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Titanic", year: 1997},
		{path: "/movies/Gladiator.2000.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Gladiator", year: 2000},
		{path: "/movies/Alien.1979.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Alien", year: 1979},
		{path: "/movies/Aliens.1986.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Aliens", year: 1986},
		{path: "/movies/Jurassic.Park.1993.2160p.UHD.mkv", typ: "Movie", title: "Jurassic Park", year: 1993},
		{path: "/movies/Back.to.the.Future.1985.2160p.UHD.mkv", typ: "Movie", title: "Back to the Future", year: 1985},
		{path: "/movies/Terminator.2.Judgment.Day.1991.2160p.mkv", typ: "Movie", title: "Terminator 2 Judgment Day", year: 1991},
		{path: "/movies/Die.Hard.1988.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Die Hard", year: 1988},
		{path: "/movies/Heat.1995.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Heat", year: 1995},
		{path: "/movies/Casino.1995.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Casino", year: 1995},
		{path: "/movies/Shutter.Island.2010.2160p.UHD.mkv", typ: "Movie", title: "Shutter Island", year: 2010},
		{path: "/movies/The.Wolf.of.Wall.Street.2013.2160p.mkv", typ: "Movie", title: "The Wolf of Wall Street", year: 2013},
		{path: "/movies/No.Country.for.Old.Men.2007.1080p.mkv", typ: "Movie", title: "No Country for Old Men", year: 2007},
		{path: "/movies/There.Will.Be.Blood.2007.1080p.mkv", typ: "Movie", title: "There Will Be Blood", year: 2007},
		{path: "/movies/Zodiac.2007.1080p.BluRay.mkv", typ: "Movie", title: "Zodiac", year: 2007},
		{path: "/movies/Gone.Girl.2014.1080p.BluRay.mkv", typ: "Movie", title: "Gone Girl", year: 2014},
		{path: "/movies/The.Social.Network.2010.2160p.mkv", typ: "Movie", title: "The Social Network", year: 2010},
		{path: "/movies/Her.2013.1080p.BluRay.x264.mkv", typ: "Movie", title: "Her", year: 2013},
		{path: "/movies/Ex.Machina.2014.2160p.UHD.mkv", typ: "Movie", title: "Ex Machina", year: 2014},
		{path: "/movies/Drive.2011.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Drive", year: 2011},
		{path: "/movies/Nightcrawler.2014.1080p.BluRay.mkv", typ: "Movie", title: "Nightcrawler", year: 2014},
		{path: "/movies/Sicario.2015.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Sicario", year: 2015},
		{path: "/movies/Prisoners.2013.1080p.BluRay.mkv", typ: "Movie", title: "Prisoners", year: 2013},
		{path: "/movies/Dunkirk.2017.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Dunkirk", year: 2017},
		{path: "/movies/Tenet.2020.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Tenet", year: 2020},
		{path: "/movies/Knives.Out.2019.2160p.UHD.mkv", typ: "Movie", title: "Knives Out", year: 2019},
		{path: "/movies/Get.Out.2017.2160p.UHD.BluRay.mkv", typ: "Movie", title: "Get Out", year: 2017},
		{path: "/movies/The.Grand.Budapest.Hotel.2014.1080p.mkv", typ: "Movie", title: "The Grand Budapest Hotel", year: 2014},
		{path: "/movies/Moonlight.2016.1080p.BluRay.mkv", typ: "Movie", title: "Moonlight", year: 2016},
		{path: "/movies/Past.Lives.2023.1080p.WEB-DL.mkv", typ: "Movie", title: "Past Lives", year: 2023},
		{path: "/movies/Anatomy.of.a.Fall.2023.1080p.mkv", typ: "Movie", title: "Anatomy of a Fall", year: 2023},
		{path: "/movies/The.Holdovers.2023.1080p.WEB-DL.mkv", typ: "Movie", title: "The Holdovers", year: 2023},
		{path: "/movies/Poor.Things.2023.2160p.WEB-DL.mkv", typ: "Movie", title: "Poor Things", year: 2023},
		{path: "/movies/The.Zone.of.Interest.2023.1080p.mkv", typ: "Movie", title: "The Zone of Interest", year: 2023},
		{path: "/movies/长安三万里 (2023) 2160p WEB-DL.mp4", typ: "Movie", title: "长安三万里", year: 2023},
		{path: "/movies/封神第一部.2023.2160p.H265.mp4", typ: "Movie", title: "封神第一部", year: 2023},
		{path: "/movies/我不是药神.2018.1080p.BluRay.mkv", typ: "Movie", title: "我不是药神", year: 2018},
		{path: "/movies/哪吒之魔童降世.2019.2160p.WEB-DL.mp4", typ: "Movie", title: "哪吒之魔童降世", year: 2019},
		{path: "/movies/大话西游之大圣娶亲.1995.1080p.mkv", typ: "Movie", title: "大话西游之大圣娶亲", year: 1995},
		{path: "/movies/活着.1994.1080p.BluRay.mkv", typ: "Movie", title: "活着", year: 1994},
		{path: "/movies/鬼子来了.2000.1080p.BluRay.mkv", typ: "Movie", title: "鬼子来了", year: 2000},
		{path: "/movies/阳光灿烂的日子.1994.1080p.mkv", typ: "Movie", title: "阳光灿烂的日子", year: 1994},
		{path: "/movies/一一.2000.1080p.Criterion.mkv", typ: "Movie", title: "一一", year: 2000},
		{path: "/movies/牯岭街少年杀人事件.1991.1080p.mkv", typ: "Movie", title: "牯岭街少年杀人事件", year: 1991},
		{path: "/movies/悲情城市.1989.1080p.BluRay.mkv", typ: "Movie", title: "悲情城市", year: 1989},
		{path: "/movies/七武士.1954.1080p.BluRay.mkv", typ: "Movie", title: "七武士", year: 1954},
		{path: "/movies/罗生门.1950.1080p.BluRay.mkv", typ: "Movie", title: "罗生门", year: 1950},
		{path: "/movies/东京物语.1953.1080p.Criterion.mkv", typ: "Movie", title: "东京物语", year: 1953},
		{path: "/movies/幽灵公主.1997.1080p.BluRay.mkv", typ: "Movie", title: "幽灵公主", year: 1997},
		{path: "/movies/龙猫.1988.1080p.BluRay.mp4", typ: "Movie", title: "龙猫", year: 1988},
		{path: "/movies/风之谷.1984.1080p.BluRay.mkv", typ: "Movie", title: "风之谷", year: 1984},
		{path: "/movies/攻壳机动队.1995.2160p.UHD.mkv", typ: "Movie", title: "攻壳机动队", year: 1995},
		{path: "/movies/阿基拉.1988.2160p.UHD.BluRay.mkv", typ: "Movie", title: "阿基拉", year: 1988},
		{path: "/movies/老男孩.2003.2160p.UHD.BluRay.mkv", typ: "Movie", title: "老男孩", year: 2003},
		{path: "/movies/杀人回忆.2003.1080p.BluRay.mkv", typ: "Movie", title: "杀人回忆", year: 2003},
		{path: "/movies/燃烧.2018.1080p.BluRay.mkv", typ: "Movie", title: "燃烧", year: 2018},
		{path: "/movies/分手的决心.2022.1080p.WEB-DL.mkv", typ: "Movie", title: "分手的决心", year: 2022},
		{path: "/movies/Spider-Man.Into.the.Spider-Verse.2018.2160p.mkv.strm", typ: "Movie", title: "Spider-Man Into the Spider-Verse", year: 2018},
		{path: "/movies/Spider-Man.Across.the.Spider-Verse.2023.2160p.mp4.strm", typ: "Movie", title: "Spider-Man Across the Spider-Verse", year: 2023},
		{path: "/movies/The.Boy.and.the.Heron.2023.2160p.UHD.mkv", typ: "Movie", title: "The Boy and the Heron", year: 2023},

		// 90 distinct TV episodes across varied series, seasons, formats
		{path: "/tv/Breaking.Bad.S01E01.1080p.BluRay.mkv", typ: "Episode", title: "Breaking Bad", season: 1, episode: 1},
		{path: "/tv/Breaking.Bad.S01E02.1080p.BluRay.mkv", typ: "Episode", title: "Breaking Bad", season: 1, episode: 2},
		{path: "/tv/Breaking.Bad.S05E14.2160p.UHD.mkv", typ: "Episode", title: "Breaking Bad", season: 5, episode: 14},
		{path: "/tv/Better.Call.Saul.S06E13.1080p.WEB-DL.mkv", typ: "Episode", title: "Better Call Saul", season: 6, episode: 13},
		{path: "/tv/The.Wire.S04E09.1080p.BluRay.mkv", typ: "Episode", title: "The Wire", season: 4, episode: 9},
		{path: "/tv/The.Sopranos.S02E13.1080p.BluRay.mkv", typ: "Episode", title: "The Sopranos", season: 2, episode: 13},
		{path: "/tv/Chernobyl.S01E05.2160p.UHD.BluRay.mkv", typ: "Episode", title: "Chernobyl", season: 1, episode: 5},
		{path: "/tv/Band.of.Brothers.S01E09.1080p.BluRay.mkv", typ: "Episode", title: "Band of Brothers", season: 1, episode: 9},
		{path: "/tv/Severance.S01E09.2160p.ATVP.WEB-DL.mkv", typ: "Episode", title: "Severance", season: 1, episode: 9},
		{path: "/tv/Severance.S02E01.2160p.ATVP.WEB-DL.mkv", typ: "Episode", title: "Severance", season: 2, episode: 1},
		{path: "/tv/Succession.S04E03.2160p.HMAX.WEB-DL.mkv", typ: "Episode", title: "Succession", season: 4, episode: 3},
		{path: "/tv/Andor.S01E10.2160p.DSNP.WEB-DL.mkv", typ: "Episode", title: "Andor", season: 1, episode: 10},
		{path: "/tv/The.Last.of.Us.S01E03.2160p.HMAX.WEB-DL.mkv.strm", typ: "Episode", title: "The Last of Us", season: 1, episode: 3},
		{path: "/tv/House.of.the.Dragon.S02E04.2160p.MAX.mkv", typ: "Episode", title: "House of the Dragon", season: 2, episode: 4},
		{path: "/tv/Game.of.Thrones.S03E09.2160p.UHD.mkv", typ: "Episode", title: "Game of Thrones", season: 3, episode: 9},
		{path: "/tv/Shogun (2024)/Season 01/Shogun.2024.S01E04.1080p.mkv", typ: "Episode", title: "Shogun", year: 2024, season: 1, episode: 4},
		{path: "/tv/Fallout (2024)/Season 01/Fallout.S01E01.2160p.AMZN.mkv", typ: "Episode", title: "Fallout", season: 1, episode: 1},
		{path: "/tv/Dark.S02E06.1080p.NF.WEB-DL.mkv", typ: "Episode", title: "Dark", season: 2, episode: 6},
		{path: "/tv/Mr.Robot.S04E07.1080p.AMZN.WEB-DL.mkv", typ: "Episode", title: "Mr Robot", season: 4, episode: 7},
		{path: "/tv/Fargo.S01E06.1080p.BluRay.mkv", typ: "Episode", title: "Fargo", season: 1, episode: 6},
		{path: "/tv/True.Detective.S01E04.1080p.BluRay.mkv", typ: "Episode", title: "True Detective", season: 1, episode: 4},
		{path: "/tv/Mindhunter.S02E05.1080p.NF.WEB-DL.mkv", typ: "Episode", title: "Mindhunter", season: 2, episode: 5},
		{path: "/tv/Twin.Peaks.S01E01.1080p.BluRay.mkv", typ: "Episode", title: "Twin Peaks", season: 1, episode: 1},
		{path: "/tv/Mad.Men.S05E11.1080p.BluRay.mkv", typ: "Episode", title: "Mad Men", season: 5, episode: 11},
		{path: "/tv/The.Bear.S02E07.2160p.HULU.WEB-DL.mkv", typ: "Episode", title: "The Bear", season: 2, episode: 7},
		{path: "/tv/The.White.Lotus.S02E07.2160p.HMAX.mkv", typ: "Episode", title: "The White Lotus", season: 2, episode: 7},
		{path: "/tv/Arcane.S01E09.2160p.NF.WEB-DL.mkv", typ: "Episode", title: "Arcane", season: 1, episode: 9},
		{path: "/tv/Arcane.S02E06.2160p.UHD.BluRay.mkv", typ: "Episode", title: "Arcane", season: 2, episode: 6},
		{path: "/tv/Attack.on.Titan.S03E17.1080p.BluRay.mkv", typ: "Episode", title: "Attack on Titan", season: 3, episode: 17},
		{path: "/tv/Frieren/Season 1/Frieren.S01E12.1080p.WEB-DL.mkv", typ: "Episode", title: "Frieren", season: 1, episode: 12},
		{path: "/tv/Vinland.Saga.S02E24.1080p.WEB-DL.mkv", typ: "Episode", title: "Vinland Saga", season: 2, episode: 24},
		{path: "/tv/Cowboy.Bebop.S01E05.1080p.BluRay.mkv", typ: "Episode", title: "Cowboy Bebop", season: 1, episode: 5},
		{path: "/tv/Neon.Genesis.Evangelion.S01E24.1080p.mkv", typ: "Episode", title: "Neon Genesis Evangelion", season: 1, episode: 24},
		{path: "/tv/Steins.Gate.S01E22.1080p.BluRay.mkv", typ: "Episode", title: "Steins Gate", season: 1, episode: 22},
		{path: "/tv/Friends.10x18.720p.HDTV.mkv", typ: "Episode", title: "Friends", season: 10, episode: 18},
		{path: "/tv/The.Office.US.07x22.1080p.BluRay.mkv", typ: "Episode", title: "The Office US", season: 7, episode: 22},
		{path: "/tv/Seinfeld.04x11.1080p.NF.WEB-DL.mkv", typ: "Episode", title: "Seinfeld", season: 4, episode: 11},
		{path: "/tv/Parks.and.Recreation.03x13.1080p.mkv", typ: "Episode", title: "Parks and Recreation", season: 3, episode: 13},
		{path: "/tv/Ted.Lasso.S02E05.2160p.ATVP.WEB-DL.mkv", typ: "Episode", title: "Ted Lasso", season: 2, episode: 5},
		{path: "/tv/Fleabag.S02E06.1080p.AMZN.WEB-DL.mkv", typ: "Episode", title: "Fleabag", season: 2, episode: 6},
		{path: "/tv/Sherlock.S02E01.1080p.BluRay.mkv", typ: "Episode", title: "Sherlock", season: 2, episode: 1},
		{path: "/tv/Black.Mirror.S04E01.2160p.NF.WEB-DL.mkv", typ: "Episode", title: "Black Mirror", season: 4, episode: 1},
		{path: "/tv/Stranger.Things.S04E07.2160p.NF.mkv", typ: "Episode", title: "Stranger Things", season: 4, episode: 7},
		{path: "/tv/The.Mandalorian.S02E08.2160p.DSNP.mkv", typ: "Episode", title: "The Mandalorian", season: 2, episode: 8},
		{path: "/tv/The.Boys.S03E06.2160p.AMZN.WEB-DL.mkv", typ: "Episode", title: "The Boys", season: 3, episode: 6},
		{path: "/tv/Invincible.S01E08.1080p.AMZN.WEB-DL.mkv", typ: "Episode", title: "Invincible", season: 1, episode: 8},
		{path: "/tv/Silo.S01E10.2160p.ATVP.WEB-DL.mkv", typ: "Episode", title: "Silo", season: 1, episode: 10},
		{path: "/tv/Foundation.S02E09.2160p.ATVP.WEB-DL.mkv", typ: "Episode", title: "Foundation", season: 2, episode: 9},
		{path: "/tv/For.All.Mankind.S03E10.2160p.ATVP.mkv", typ: "Episode", title: "For All Mankind", season: 3, episode: 10},
		{path: "/tv/The.Expanse.S05E04.2160p.AMZN.WEB-DL.mkv", typ: "Episode", title: "The Expanse", season: 5, episode: 4},
		{path: "/tv/Westworld.S01E10.2160p.UHD.BluRay.mkv", typ: "Episode", title: "Westworld", season: 1, episode: 10},
		{path: "/tv/Lost.S03E22.1080p.BluRay.mkv", typ: "Episode", title: "Lost", season: 3, episode: 22},
		{path: "/tv/The.Leftovers.S02E08.1080p.BluRay.mkv", typ: "Episode", title: "The Leftovers", season: 2, episode: 8},
		{path: "/tv/Watchmen.S01E06.1080p.HMAX.WEB-DL.mkv", typ: "Episode", title: "Watchmen", season: 1, episode: 6},
		{path: "/tv/Devs.S01E08.1080p.HULU.WEB-DL.mkv", typ: "Episode", title: "Devs", season: 1, episode: 8},
		{path: "/tv/三体.S01E05.2023.2160p.WEB-DL.mp4", typ: "Episode", title: "三体", season: 1, episode: 5},
		{path: "/tv/漫长的季节.S01E12.2023.2160p.WEB-DL.mp4", typ: "Episode", title: "漫长的季节", season: 1, episode: 12},
		{path: "/tv/沉默的真相.S01E08.2020.1080p.WEB-DL.mp4", typ: "Episode", title: "沉默的真相", season: 1, episode: 8},
		{path: "/tv/隐秘的角落.S01E12.2020.1080p.WEB-DL.mp4", typ: "Episode", title: "隐秘的角落", season: 1, episode: 12},
		{path: "/tv/白夜追凶.S01E16.2017.1080p.WEB-DL.mp4", typ: "Episode", title: "白夜追凶", season: 1, episode: 16},
		{path: "/tv/庆余年/Season 02/庆余年 第03集 1080p.mp4", typ: "Episode", title: "庆余年", season: 2, episode: 3},
		{path: "/tv/琅琊榜/Season 01/琅琊榜 第54集 1080p.mkv", typ: "Episode", title: "琅琊榜", season: 1, episode: 54},
		{path: "/tv/大明王朝1566/Season 01/大明王朝1566 第01集 1080p.mp4", typ: "Episode", title: "大明王朝1566", season: 1, episode: 1},
		{path: "/tv/武林外传/Season 01/武林外传 第80集 1080p.mkv", typ: "Episode", title: "武林外传", season: 1, episode: 80},
		{path: "/tv/繁花/Season 01/繁花 EP08 4K.mp4", typ: "Episode", title: "繁花", season: 1, episode: 8},
		{path: "/tv/狂飙/Season 01/狂飙 EP39 4K.mp4", typ: "Episode", title: "狂飙", season: 1, episode: 39},
		{path: "/tv/长安十二时辰.S01E24.2019.2160p.mp4", typ: "Episode", title: "长安十二时辰", season: 1, episode: 24},
		{path: "/tv/毛骗.S03E10.2015.1080p.WEB-DL.mp4", typ: "Episode", title: "毛骗", season: 3, episode: 10},
		{path: "/tv/觉醒年代.S01E43.2021.1080p.mp4", typ: "Episode", title: "觉醒年代", season: 1, episode: 43},
		{path: "/tv/山海情.S01E23.2021.1080p.WEB-DL.mp4", typ: "Episode", title: "山海情", season: 1, episode: 23},
		{path: "/tv/去有风的地方.S01E01.2023.2160p.mp4", typ: "Episode", title: "去有风的地方", season: 1, episode: 1},
		{path: "/tv/我的阿勒泰.S01E08.2024.2160p.mp4", typ: "Episode", title: "我的阿勒泰", season: 1, episode: 8},
		{path: "/tv/唐朝诡事录.S02E20.2024.2160p.mp4", typ: "Episode", title: "唐朝诡事录", season: 2, episode: 20},
		{path: "/tv/莲花楼.S01E40.2023.2160p.mp4", typ: "Episode", title: "莲花楼", season: 1, episode: 40},
		{path: "/tv/天盛长歌.S01E12.2018.1080p.mp4", typ: "Episode", title: "天盛长歌", season: 1, episode: 12},
		{path: "/tv/请回答1988.S01E19.2015.1080p.mkv", typ: "Episode", title: "请回答1988", season: 1, episode: 19},
		{path: "/tv/机智的医生生活.S02E12.2021.1080p.mkv", typ: "Episode", title: "机智的医生生活", season: 2, episode: 12},
		{path: "/tv/信号.S01E16.2016.1080p.BluRay.mkv", typ: "Episode", title: "信号", season: 1, episode: 16},
		{path: "/tv/秘密森林.S01E15.2017.1080p.NF.mkv", typ: "Episode", title: "秘密森林", season: 1, episode: 15},
		{path: "/tv/非自然死亡.S01E10.2018.1080p.mkv", typ: "Episode", title: "非自然死亡", season: 1, episode: 10},
		{path: "/tv/半泽直树.S01E10.2013.1080p.BluRay.mkv", typ: "Episode", title: "半泽直树", season: 1, episode: 10},
		{path: "/tv/白色巨塔.S01E21.2003.1080p.BluRay.mkv", typ: "Episode", title: "白色巨塔", season: 1, episode: 21},
		{path: "/tv/Legal.High.S01E11.1080p.BluRay.mkv", typ: "Episode", title: "Legal High", season: 1, episode: 11},
		{path: "/tv/胜者即是正义.S02E10.2013.1080p.mkv", typ: "Episode", title: "胜者即是正义", season: 2, episode: 10},
		{path: "/tv/重启人生.S01E10.2023.1080p.WEB-DL.mkv", typ: "Episode", title: "重启人生", season: 1, episode: 10},
		{path: "/tv/孤独的美食家.S10E12.2022.1080p.mp4", typ: "Episode", title: "孤独的美食家", season: 10, episode: 12},
		{path: "/tv/Planet.Earth.II.S01E01.2160p.UHD.mkv", typ: "Episode", title: "Planet Earth II", season: 1, episode: 1},
		{path: "/tv/Blue.Planet.II.S01E03.2160p.UHD.mkv", typ: "Episode", title: "Blue Planet II", season: 1, episode: 3},
		{path: "/tv/风味人间.S01E01.2018.2160p.WEB-DL.mp4", typ: "Episode", title: "风味人间", season: 1, episode: 1},
		{path: "/tv/河西走廊.S01E06.2015.1080p.mp4", typ: "Episode", title: "河西走廊", season: 1, episode: 6},

		// 10 distinct ambiguous / noise cases that MUST trigger manual confirmation
		{path: "/downloads/1234.mkv", ambig: true},
		{path: "/downloads/sample.mp4", ambig: true},
		{path: "/downloads/DSC0012.mp4", ambig: true},
		{path: "/downloads/IMG_9981.mov", ambig: true},
		{path: "/downloads/video.mkv", ambig: true},
		{path: "/downloads/unknown.avi", ambig: true},
		{path: "/downloads/trailer.mp4", ambig: true},
		{path: "/downloads/test.mp4", ambig: true},
		{path: "/downloads/cam01.mp4", ambig: true},
		{path: "/downloads/Show/Season 01/part_a.mkv", ambig: true},
	}

	if len(cases) != 200 {
		t.Fatalf("expected 200 distinct samples, got %d", len(cases))
	}

	seenPaths := make(map[string]bool, len(cases))
	correct := 0
	for _, c := range cases {
		if seenPaths[c.path] {
			t.Fatalf("duplicate sample path detected: %s", c.path)
		}
		seenPaths[c.path] = true

		got := ParseFilename(c.path)
		if c.ambig {
			if got.Ambiguous {
				correct++
			}
			continue
		}
		if got.Type == c.typ && got.Title == c.title && (c.year == 0 || got.Year == c.year) && got.Season == c.season && got.Episode == c.episode && !got.Ambiguous {
			correct++
		} else {
			t.Logf("mismatch for %s: got %+v, want %+v", c.path, got, c)
		}
	}

	rate := float64(correct) / float64(len(cases)) * 100
	t.Logf("FR-03 200-distinct-sample accuracy: %d/200 (%.1f%%)", correct, rate)
	if correct < 180 {
		t.Fatalf("expected >= 180/200 (90%%), got %d/200", correct)
	}
}

func FuzzParseFilename(f *testing.F) {
	seeds := []string{
		"/movies/Inception.2010.2160p.BluRay.x265.mkv",
		"/tv/Breaking.Bad.S05E16.Felina.1080p.WEB-DL.mp4",
		"/tv/繁花.Blossoms.Shanghai.S01E01.2023.4K.mp4",
		"/downloads/1234.mkv",
		"/downloads/sample.mp4",
		"../../../etc/passwd",
		"",
		"....S999E999.1900.2099.mkv",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		res := ParseFilename(p)
		if res.Confidence < 0 || res.Confidence > 1 {
			t.Fatalf("out-of-range confidence %v for %q", res.Confidence, p)
		}
		if res.Type != "Movie" && res.Type != "Episode" {
			t.Fatalf("unexpected type %q for %q", res.Type, p)
		}
	})
}

func TestParseFilenameObfuscatedAndRealWorldCases(t *testing.T) {
	type check struct {
		name    string
		path    string
		typ     string
		title   string
		year    int
		season  int
		episode int
		tmdbID  string
		imdbID  string
		altWant string
	}

	cases := []check{
		{
			name:  "zero-width invisible chars",
			path:  "/movies/流\u200b浪\u200b地\u200b球2.2023.4K.mp4",
			typ:   "Movie",
			title: "流浪地球2",
			year:  2023,
		},
		{
			name:  "fullwidth ascii & brackets",
			path:  "/movies/Ｉｎｃｅｐｔｉｏｎ（２０１０）１０８０Ｐ.mkv",
			typ:   "Movie",
			title: "Inception",
			year:  2010,
		},
		{
			name:  "cjk hyphen obfuscation",
			path:  "/movies/流-浪-地-球-2.2023.WEB-DL.mp4",
			typ:   "Movie",
			title: "流浪地球2",
			year:  2023,
		},
		{
			name:  "cjk underscore obfuscation",
			path:  "/movies/盗_梦_空_间.2010.4K.mp4",
			typ:   "Movie",
			title: "盗梦空间",
			year:  2010,
		},
		{
			name:    "cjk dot obfuscation tv",
			path:    "/tv/庆.余.年.S01E01.mp4",
			typ:     "Episode",
			title:   "庆余年",
			season:  1,
			episode: 1,
		},
		{
			name:    "cjk decorative star obfuscation",
			path:    "/tv/狂★飙.第01集.1080p.mp4",
			typ:     "Episode",
			title:   "狂飙",
			season:  1,
			episode: 1,
		},
		{
			name:  "cjk space obfuscation",
			path:  "/movies/流 浪 地 球 2.2023.mp4",
			typ:   "Movie",
			title: "流浪地球2",
			year:  2023,
		},
		{
			name:  "site domain ad prefix",
			path:  "/movies/阳光电影www.ygdy8.com.盗梦空间.2010.BD.1080p.中英双字.mkv",
			typ:   "Movie",
			title: "盗梦空间",
			year:  2010,
		},
		{
			name:  "chinese brackets and promo suffix",
			path:  "/movies/【电影天堂】《让子弹飞》2010.国语中字.无水印.mp4",
			typ:   "Movie",
			title: "让子弹飞",
			year:  2010,
		},
		{
			name:  "promo bracket prefix",
			path:  "/movies/[更多资源关注公众号test]奥本海默.2023.4K.杜比视界.mkv",
			typ:   "Movie",
			title: "奥本海默",
			year:  2023,
		},
		{
			name:  "tech tags without year (english)",
			path:  "/movies/Inception.1080p.BluRay.x264-SPARKS.mkv",
			typ:   "Movie",
			title: "Inception",
		},
		{
			name:  "tech tags without year (chinese)",
			path:  "/movies/流浪地球2.2160p.WEB-DL.H265.HDR10+.国语中字-FRDS.mp4",
			typ:   "Movie",
			title: "流浪地球2",
		},
		{
			name:    "bilingual movie splits primary and alt",
			path:    "/movies/盗梦空间.Inception.2010.2160p.BluRay.mkv",
			typ:     "Movie",
			title:   "盗梦空间",
			year:    2010,
			altWant: "Inception",
		},
		{
			name:    "bilingual tv splits primary and alt",
			path:    "/tv/繁花.Blossoms.Shanghai.S01E01.2023.4K.mp4",
			typ:     "Episode",
			title:   "繁花",
			year:    2023,
			season:  1,
			episode: 1,
			altWant: "Blossoms Shanghai",
		},
		{
			name:    "anime fansub dash episode",
			path:    "/anime/[ANi] 葬送的芙莉莲 - 12 [1080P][Baha][WEB-DL][CHT].mp4",
			typ:     "Episode",
			title:   "葬送的芙莉莲",
			season:  1,
			episode: 12,
		},
		{
			name:    "anime fansub english dash episode",
			path:    "/anime/[Lilith-Raws] Sousou no Frieren - 01 [1080p].mkv",
			typ:     "Episode",
			title:   "Sousou no Frieren",
			season:  1,
			episode: 1,
		},
		{
			name:    "all bracketed fansub release",
			path:    "/anime/[字幕组][葬送的芙莉莲][05][1080P].mkv",
			typ:     "Episode",
			title:   "葬送的芙莉莲",
			season:  1,
			episode: 5,
		},
		{
			name:    "chinese numerals season and episode",
			path:    "/tv/庆余年.第二季.第十二集.4K.mp4",
			typ:     "Episode",
			title:   "庆余年",
			season:  2,
			episode: 12,
		},
		{
			name:   "embedded tmdb id",
			path:   "/movies/流浪地球2 {tmdb-842675}.2023.4K.mkv",
			typ:    "Movie",
			title:  "流浪地球2",
			year:   2023,
			tmdbID: "842675",
		},
		{
			name:   "embedded imdb id",
			path:   "/movies/Oppenheimer (2023) [imdb-tt15398776].mkv",
			typ:    "Movie",
			title:  "Oppenheimer",
			year:   2023,
			imdbID: "tt15398776",
		},
		{
			name:  "hash obfuscated filename recovers from parent dir",
			path:  "/downloads/流浪地球2.2023.4K.HDR/a9f3e21b8c7d.mkv",
			typ:   "Movie",
			title: "流浪地球2",
			year:  2023,
		},
		{
			name:    "numeric episode filename recovers from non-generic season dir",
			path:    "/downloads/庆余年.2019.S01.4K/01.mp4",
			typ:     "Episode",
			title:   "庆余年",
			year:    2019,
			season:  1,
			episode: 1,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ParseFilename(c.path)
			if got.Ambiguous {
				t.Fatalf("expected non-ambiguous parse for %q, got %+v", c.path, got)
			}
			if got.Type != c.typ || got.Title != c.title || got.Year != c.year || got.Season != c.season || got.Episode != c.episode {
				t.Fatalf("mismatch for %q: got=%+v, want typ=%s title=%q year=%d S%dE%d", c.path, got, c.typ, c.title, c.year, c.season, c.episode)
			}
			if c.tmdbID != "" && got.TMDBID != c.tmdbID {
				t.Fatalf("tmdbID mismatch: got %q want %q", got.TMDBID, c.tmdbID)
			}
			if c.imdbID != "" && got.IMDBID != c.imdbID {
				t.Fatalf("imdbID mismatch: got %q want %q", got.IMDBID, c.imdbID)
			}
			if c.altWant != "" {
				found := false
				for _, a := range got.AltTitles {
					if a == c.altWant {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected AltTitles to contain %q, got %v", c.altWant, got.AltTitles)
				}
			}
		})
	}
}

func TestCleanMediaTitleAndBuildSearchQueries(t *testing.T) {
	if got := CleanMediaTitle("【电影天堂】流-浪-地-球-2.2023.4K.HDR10+.国语中字"); got != "流浪地球2" {
		t.Fatalf("CleanMediaTitle unexpected: %q", got)
	}
	queries, tmdbID, imdbID := BuildSearchQueries(
		"盗梦空间.Inception.2010.BluRay",
		"/movies/盗梦空间 (2010) {tmdb-27205} [imdb-tt1375666].mkv",
	)
	if tmdbID != "27205" || imdbID != "tt1375666" {
		t.Fatalf("unexpected extracted ids: tmdb=%q imdb=%q", tmdbID, imdbID)
	}
	wantPrefixes := []string{"盗梦空间 Inception", "盗梦空间", "Inception"}
	if len(queries) < 3 || !reflect.DeepEqual(queries[:3], wantPrefixes) {
		t.Fatalf("unexpected BuildSearchQueries order: got %v, want prefix %v", queries, wantPrefixes)
	}
}

func TestParseStrmFilenamesWithoutInnerVideoExt(t *testing.T) {
	cases := []struct {
		path    string
		typ     string
		title   string
		year    int
		season  int
		episode int
	}{
		{path: "/tv/Show/Season 01/Show.S01E01.strm", typ: "Episode", title: "Show", season: 1, episode: 1},
		{path: "/movies/Inception.2010.2160p.strm", typ: "Movie", title: "Inception", year: 2010},
		{path: "/movies/Interstellar.2014.strm", typ: "Movie", title: "Interstellar", year: 2014},
		{path: "/movies/Dune.2021.mkv.strm", typ: "Movie", title: "Dune", year: 2021},
	}
	for _, c := range cases {
		got := ParseFilename(c.path)
		if got.Type != c.typ || got.Title != c.title || got.Year != c.year || got.Season != c.season || got.Episode != c.episode {
			t.Fatalf("ParseFilename(%q) = %+v, want typ=%s title=%q year=%d S%dE%d",
				c.path, got, c.typ, c.title, c.year, c.season, c.episode)
		}
	}
}
